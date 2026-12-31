// Package promote는 통과한 배포 확인으로 promote_deploy 제안을 만든다. 승격도 제출도 하지 않는다.
// 형식과 조건은 docs/design/v0.2.md의 「승격 제안의 출력 형식」에 있다.
package promote

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ai-workkit/deploy-check/report"
	"github.com/ai-workkit/deploy-check/run"
)

// ActionType은 ontology 액션 유형의 이름이다.
const ActionType = "promote_deploy"

const (
	schemaVersion = 1
	maxNotes      = 65536 // promote_deploy의 notes 상한
	maxValue      = 1024  // object_ref와 enum 값의 바이트 상한
)

// ErrNotEligible은 확인 결과가 제안을 만드는 조건에 맞지 않는다는 오류다.
var ErrNotEligible = errors.New("승격을 제안할 수 없음")

// ontology의 sha 타입. 접두어 없는 소문자 16진 40자나 64자다.
var (
	digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	commitPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
)

// Request는 보고에 없어 호출한 쪽이 정하는 값이다.
type Request struct {
	Service  string // Service 객체 id
	FromEnv  string
	ToEnv    string
	CheckRun string // CheckRun 객체 id
}

// Proposal은 proposal.json의 내용이다.
type Proposal struct {
	SchemaVersion int          `json:"schema_version"`
	ActionType    string       `json:"action_type"`
	Params        Params       `json:"params"`
	Attachments   []Attachment `json:"attachments"`
	Reason        string       `json:"reason"`
	BoundSHA      string       `json:"bound_sha"` // 확인을 시작시킨 설정 저장소 커밋
	EvidenceRefs  []string     `json:"evidence_refs"`
}

// Params는 promote_deploy의 파라미터다. 필드 순서는 액션 정의와 같다.
type Params struct {
	Service     string `json:"service"`
	FromEnv     string `json:"from_env"`
	ToEnv       string `json:"to_env"`
	ImageDigest string `json:"image_digest"` // sha256: 접두어 없음
	CheckRun    string `json:"check_run"`
	Notes       string `json:"notes"` // Attachments의 이름
}

// Attachment는 제안과 함께 내는 파일이다.
type Attachment struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int    `json:"size"`
}

// Check는 객체 id와 환경 이름의 형식을 본다. 객체와 환경이 실제로 있는지는 제안을 받는 쪽이 본다.
func (q Request) Check() error {
	errs := []error{
		checkObject("service", q.Service, "service:"),
		checkObject("check_run", q.CheckRun, "check_run:"),
		checkValue("from_env", q.FromEnv),
		checkValue("to_env", q.ToEnv),
	}
	if q.FromEnv == q.ToEnv {
		errs = append(errs, errors.New("from_env와 to_env가 같음"))
	}
	return errors.Join(errs...)
}

func checkObject(name, value, prefix string) error {
	if key, ok := strings.CutPrefix(value, prefix); !ok || key == "" {
		return fmt.Errorf("%s %q는 %s<출처 키> 형식이어야 함", name, value, prefix)
	}
	return checkValue(name, value)
}

func checkValue(name, value string) error {
	if value == "" || len(value) > maxValue || !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
		return fmt.Errorf("%s는 제어 문자 없는 1~%d바이트여야 함", name, maxValue)
	}
	return nil
}

// New는 r이 조건에 모두 맞을 때만 제안을 만든다. 맞지 않으면 ErrNotEligible로 감싼 오류다.
func New(r report.Report, q Request) (Proposal, error) {
	if err := q.Check(); err != nil {
		return Proposal{}, err
	}
	digest, hasPrefix := strings.CutPrefix(r.Expect.ImageDigest, "sha256:")
	var why string
	switch {
	case r.Verdict != run.Pass:
		why = fmt.Sprintf("전체 판정이 %q", r.Verdict)
	case !r.Expect.VersionChecked:
		why = "대상의 버전을 응답에서 확인하지 않음"
	case !hasPrefix || !digestPattern.MatchString(digest):
		why = "이미지 다이제스트가 없음"
	case !commitPattern.MatchString(r.Expect.ConfigSHA):
		why = "설정 저장소 커밋이 없음"
	case r.Notes == nil:
		why = "배포 노트가 없음"
	case r.Notes.Size > maxNotes:
		why = fmt.Sprintf("배포 노트가 %d바이트를 넘음", maxNotes)
	}
	if why != "" {
		return Proposal{}, fmt.Errorf("%w: %s", ErrNotEligible, why)
	}
	return Proposal{
		SchemaVersion: schemaVersion,
		ActionType:    ActionType,
		Params: Params{
			Service: q.Service, FromEnv: q.FromEnv, ToEnv: q.ToEnv,
			ImageDigest: digest, CheckRun: q.CheckRun, Notes: r.Notes.File,
		},
		Attachments:  []Attachment{{Name: r.Notes.File, SHA256: r.Notes.SHA256, Size: r.Notes.Size}},
		Reason:       reason(r),
		BoundSHA:     r.Expect.ConfigSHA,
		EvidenceRefs: []string{q.CheckRun},
	}, nil
}

// reason은 개수만 쓴다. 대상의 응답 값과 PR 제목은 넣지 않는다.
func reason(r report.Report) string {
	files := 0
	for _, f := range r.Expect.Files {
		if f.Verdict == run.Pass {
			files++
		}
	}
	compared := "3자 비교 없음"
	if r.Compare != nil {
		differences := 0
		for _, q := range r.Compare.Requests {
			differences += len(q.Differences)
		}
		compared = fmt.Sprintf("3자 비교 차이 %d건", differences)
	}
	return fmt.Sprintf("기대값 %d개 파일 통과, %s", files, compared)
}
