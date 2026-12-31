// Package e2e는 deploycheck의 승격 제안이 승인을 거쳐 한 번만 실행되는지 확인한다. local/e2e.sh가 부른다.
//
// 승인과 서명은 bot-approval의 approval, signature 패키지, 실행은 bot-guard의 실행 파일이다.
// 승인 게이트의 HTTP 접수는 거치지 않는다. 이유는 README.md 「승인부터 승격까지」에 있다.
package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/approval/sqlitestore"
	"github.com/ai-workkit/bot-approval/signature"
)

const (
	proposalID = "p-0123456789abcdef0123456789abcdef" // 온톨로지가 접수하며 붙이는 형식
	requester  = "person:requester"
	first      = "person:release-1"
	second     = "person:release-2"
	// promote_deploy 정의의 버전. ontology의 actions/와 다르면 실행기가 거부한다.
	version = "8656ea2b88206f7f"
)

var (
	oldDigest = strings.Repeat("a", 64)
	newDigest = strings.Repeat("d", 64)
)

// proposal은 deploycheck propose가 쓴 proposal.json이다.
type proposal struct {
	ActionType  string                 `json:"action_type"`
	Params      map[string]string      `json:"params"`
	Attachments []signature.Attachment `json:"attachments"`
	Reason      string                 `json:"reason"`
	BoundSHA    string                 `json:"bound_sha"`
}

type stack struct {
	dir, bin string
	github   *github
	gate     *approval.Gate
	card     string
}

func TestPromoteOnce(t *testing.T) {
	s := start(t)
	base, _, _ := s.github.state()
	if _, err := s.approve(t, requester); !errors.Is(err, approval.ErrSelfApproval) {
		t.Errorf("요청자의 승인: %v", err)
	}
	if res, err := s.approve(t, first); err != nil || res.Envelope != "" || res.Approvals != 1 || res.Required != 2 {
		t.Fatalf("첫 승인: %+v, %v", res, err)
	}
	if res, err := s.approve(t, first); !errors.Is(err, approval.ErrDuplicateClick) || res.Envelope != "" {
		t.Errorf("같은 사람의 두 번째 승인: %+v, %v", res, err)
	}
	res, err := s.approve(t, second)
	if err != nil || res.Envelope == "" {
		t.Fatalf("둘째 승인: %+v, %v", res, err)
	}
	if again, err := s.approve(t, second); !errors.Is(err, approval.ErrAlreadyExecuted) || again.Envelope != "" {
		t.Errorf("서명 뒤의 승인: %+v, %v", again, err)
	}

	if code, stderr := s.execute(t, res.Envelope); code != 0 {
		t.Fatalf("실행기 종료 코드 %d: %s", code, stderr)
	}
	head, commits, tip := s.github.state()
	notes, err := os.ReadFile(filepath.Join(s.dir, "out", "notes.md"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(notes)
	if commits != 2 || tip.parent != base || !strings.Contains(tip.content, linePrefix+newDigest+"\n") || strings.Contains(tip.content, oldDigest) ||
		!strings.Contains(tip.message, "\nBot-Guard-Proposal: "+proposalID+"\n") || !strings.Contains(tip.message, "Release-Notes-SHA256: "+hex.EncodeToString(sum[:])) {
		t.Errorf("커밋 %d개, 마지막 커밋 %+v", commits, tip)
	}

	// 같은 승인 문서는 다시 실행되지 않는다.
	if code, stderr := s.execute(t, res.Envelope); code != 125 || !strings.Contains(stderr, "refused: already_used:") {
		t.Errorf("두 번째 실행: 종료 코드 %d, %s", code, stderr)
	}
	if now, n, _ := s.github.state(); now != head || n != commits {
		t.Errorf("커밋이 %d개로 늘어남", n)
	}
}

func TestRejected(t *testing.T) {
	s := start(t)
	if _, err := s.approve(t, first); err != nil {
		t.Fatal(err)
	}
	if err := s.gate.Reject(t.Context(), proposalID, second); err != nil {
		t.Fatal(err)
	}
	if res, err := s.approve(t, second); !errors.Is(err, approval.ErrRejected) || res.Envelope != "" {
		t.Errorf("거절 뒤의 승인: %+v, %v", res, err)
	}
	s.wantCommits(t, 1)
}

// 확인한 커밋 위에 다른 커밋이 올라가면 승인되지 않는다.
func TestHeadMovedBeforeApproval(t *testing.T) {
	s := start(t)
	if _, err := s.approve(t, first); err != nil {
		t.Fatal(err)
	}
	s.pushByHand()
	if res, err := s.approve(t, second); !errors.Is(err, approval.ErrSHAMismatch) || res.Envelope != "" {
		t.Errorf("커밋이 바뀐 뒤의 승인: %+v, %v", res, err)
	}
	s.wantCommits(t, 2)
}

// 승인한 뒤에 바뀌면 실행기가 멈춘다.
func TestHeadMovedAfterApproval(t *testing.T) {
	s := start(t)
	if _, err := s.approve(t, first); err != nil {
		t.Fatal(err)
	}
	res, err := s.approve(t, second)
	if err != nil {
		t.Fatal(err)
	}
	s.pushByHand()
	if code, stderr := s.execute(t, res.Envelope); code != 1 || !strings.Contains(stderr, "state=failed") {
		t.Errorf("종료 코드 %d: %s", code, stderr)
	}
	s.wantCommits(t, 2)
}

func (s *stack) pushByHand() {
	_, _, tip := s.github.state()
	s.github.push("사람의 변경", tip.content+"# 메모\n")
}

func (s *stack) wantCommits(t *testing.T, want int) {
	t.Helper()
	if _, n, tip := s.github.state(); n != want || strings.Contains(tip.content, newDigest) {
		t.Errorf("커밋 %d개, 기대값 %d, 마지막 커밋 %+v", n, want, tip)
	}
}

// approve는 게이트가 클릭을 받을 때처럼 지금 커밋을 다시 읽어 승인한다.
func (s *stack) approve(t *testing.T, approver string) (approval.Result, error) {
	t.Helper()
	head, _, _ := s.github.state()
	return s.gate.ApproveCard(t.Context(), proposalID, approver, head, s.card)
}

func (s *stack) execute(t *testing.T, envelope string) (int, string) {
	t.Helper()
	file := write(t, filepath.Join(s.dir, "envelope.json"), envelope)
	cmd := exec.Command(filepath.Join(s.bin, "bot-guard"), "exec", "run", "--config", filepath.Join(s.dir, "guard.toml"),
		"--store", filepath.Join(s.dir, "exec.db"), "--envelope", file, "--attachment", "notes.md="+filepath.Join(s.dir, "out", "notes.md"))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), stderr.String()
}

// start는 통과한 결과로 제안을 만들어 승인을 기다리는 상태까지 간다.
func start(t *testing.T) *stack {
	t.Helper()
	bin := os.Getenv("E2E_BIN")
	if bin == "" {
		t.Skip("local/e2e.sh로 실행함")
	}
	s := &stack{dir: t.TempDir(), bin: bin, github: newGitHub("fake-"+hex.EncodeToString(random(t)), oldDigest)}
	server := httptest.NewServer(s.github)
	t.Cleanup(server.Close)
	p := s.propose(t)

	defs, err := signature.NewActionDefs(signature.ActionDef{
		Action: "promote_deploy", Version: version, Description: "서비스의 이미지를 다음 환경으로 승격한다", Risk: "high",
		RevertKind: "action", RevertAction: "rollback_deploy",
		Params: []signature.ParamDef{{Name: "service", Type: "object_ref"}, {Name: "from_env", Type: "enum"}, {Name: "to_env", Type: "enum"},
			{Name: "image_digest", Type: "sha"}, {Name: "check_run", Type: "object_ref"}, {Name: "notes", Type: "attachment"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	detail := signature.ActionDetail{TypeVersion: version, Attachments: p.Attachments}
	for _, name := range []string{"service", "from_env", "to_env", "image_digest", "check_run", "notes"} {
		detail.Params = append(detail.Params, signature.StringParam(name, p.Params[name]))
	}
	signer, err := signature.New(signature.Config{KeyID: "e2e", Seed: random(t), MaxTTL: 2 * time.Hour, Actions: defs,
		Action: func(approval.Record) (signature.ActionDetail, error) { return detail, nil }})
	if err != nil {
		t.Fatal(err)
	}
	s.prepareGuard(t, signer.GuardConfigKey(), server.URL)

	proposed := approval.Proposal{ID: proposalID, Action: p.ActionType, Target: p.Params["service"], Reason: p.Reason, RequestedBy: requester,
		BoundSHA: p.BoundSHA, ExpiresAt: time.Now().Add(2 * time.Hour)}
	card, err := signer.Card(proposed)
	if err != nil {
		t.Fatal(err)
	}
	if s.card, err = card.SHA256(); err != nil {
		t.Fatal(err)
	}
	proposed.CardSHA256 = s.card
	states, err := sqlitestore.Open(filepath.Join(s.dir, "approval.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = states.Close() })
	store, err := approval.NewJoinedStore(states, source{proposed})
	if err != nil {
		t.Fatal(err)
	}
	s.gate = approval.New(store, nil).WithIssuer(signer)
	s.gate.Register("promote_deploy", approval.Handler{MinApprovals: 2, Approvers: func(who string) bool { return who == first || who == second }})
	if err := s.gate.Propose(t.Context(), proposed); err != nil {
		t.Fatal(err)
	}
	return s
}

// source는 온톨로지 대신 제안의 내용을 준다.
type source struct{ p approval.Proposal }

func (s source) Proposal(context.Context, string) (approval.Proposal, error) { return s.p, nil }

// propose는 통과한 배포 확인의 결과 파일로 report와 propose를 실행한다.
func (s *stack) propose(t *testing.T) proposal {
	t.Helper()
	out := filepath.Join(s.dir, "out")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	head, _, _ := s.github.state()
	write(t, filepath.Join(out, "result.json"), fmt.Sprintf(`{"schema_version":1,"service":"demo","target_version":"v2","suite_digest":"sha256:0",
		"expected_source":"human","verdict":"pass","version_checked":true,"files":[{"name":"a.hurl","verdict":"pass"}],
		"image_digest":"sha256:%s","config_sha":%q}`, newDigest, head))
	write(t, filepath.Join(out, "notes.json"), `{"schema_version":1,"service":"demo","target_version":"v2"}`)
	write(t, filepath.Join(out, "notes.md"), "# demo v2\n")
	s.run(t, "deploycheck", "report", "--out", out)
	s.run(t, "deploycheck", "propose", "--service", "service:demo", "--check-run", "check_run:1", "--from-env", "staging", "--to-env", "prod",
		"--bot-version", "e2e", "--trigger", "human", "--data-scope", "internal", "--out", out)
	data, err := os.ReadFile(filepath.Join(out, "proposal.json"))
	if err != nil {
		t.Fatal(err)
	}
	var p proposal
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	if p.BoundSHA != head || p.Params["image_digest"] != newDigest {
		t.Fatalf("제안 %s", data)
	}
	return p
}

func (s *stack) prepareGuard(t *testing.T, key, github string) {
	t.Helper()
	token := write(t, filepath.Join(s.dir, "github.token"), s.github.token)
	write(t, filepath.Join(s.dir, "guard.toml"), fmt.Sprintf(`
[approval]
min_approvers = 2
max_ttl_secs = 7200
clock_skew_secs = 0
%s
[[exec.allow]]
action = "promote_deploy"
version = %q
targets = ["service:demo"]
approvals = 2
[exec.lists]
deploy_envs = ["staging", "prod"]
[exec.windows]
deploy_freeze = []
[exec.github]
base_url = %q
login = "example-bot"
token_file = %q
[exec.promote]
repo = %q
branch = "main"
[[exec.promote.files]]
service = "service:demo"
env = "prod"
path = %q
line_prefix = %q
`, key, version, github, token, configRepo, configPath, linePrefix))
	s.run(t, "bot-guard", "exec", "init", "--store", filepath.Join(s.dir, "exec.db"))
	// 실행기는 저장소를 만든 초까지의 승인을 거부한다.
	time.Sleep(time.Second)
}

func (s *stack) run(t *testing.T, name string, args ...string) {
	t.Helper()
	if out, err := exec.Command(filepath.Join(s.bin, name), args...).CombinedOutput(); err != nil {
		t.Fatalf("%s %s: %v\n%s", name, args[0], err, out)
	}
}

func write(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func random(t *testing.T) []byte {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}
