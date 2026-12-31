package promote

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ai-workkit/deploy-check/compare"
	"github.com/ai-workkit/deploy-check/report"
	"github.com/ai-workkit/deploy-check/run"
)

var (
	digest = strings.Repeat("d", 64)
	commit = strings.Repeat("c", 40)
	sum    = strings.Repeat("a", 64)
)

func passed() report.Report {
	return report.Report{
		SchemaVersion: 1, Service: "demo", TargetVersion: "v2", Verdict: run.Pass,
		Expect: run.Result{
			Verdict: run.Pass, VersionChecked: true, ImageDigest: "sha256:" + digest, ConfigSHA: commit,
			Files: []run.FileResult{{Name: "a.hurl", Verdict: run.Pass}, {Name: "b.hurl", Verdict: run.Pass}},
		},
		Compare: &compare.Report{Verdict: run.Pass, Requests: []compare.RequestResult{{Name: "a", Verdict: run.Pass}}},
		Notes:   &report.NotesLink{File: "notes.md", SHA256: sum, Size: 1234},
	}
}

func request() Request {
	return Request{Service: "service:demo", FromEnv: "dev", ToEnv: "prod", CheckRun: "check_run:1"}
}

// docs/design/v0.2.md 「승격 제안의 출력 형식」과 같은 모양인지 본다.
func TestNew(t *testing.T) {
	p, err := New(passed(), request())
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"schema_version":1,"action_type":"promote_deploy",` +
		`"params":{"service":"service:demo","from_env":"dev","to_env":"prod","image_digest":"` + digest + `",` +
		`"check_run":"check_run:1","notes":"notes.md"},` +
		`"attachments":[{"name":"notes.md","sha256":"` + sum + `","size":1234}],` +
		`"reason":"기대값 2개 파일 통과, 3자 비교 차이 0건",` +
		`"bound_sha":"` + commit + `","evidence_refs":["check_run:1"]}`
	if string(got) != want {
		t.Errorf("proposal:\n%s\nwant:\n%s", got, want)
	}
}

// 비교를 하지 않은 통과를 차이 0건으로 적지 않는다.
func TestNewWithoutCompare(t *testing.T) {
	r := passed()
	r.Compare = nil
	p, err := New(r, request())
	if err != nil {
		t.Fatal(err)
	}
	if want := "기대값 2개 파일 통과, 3자 비교 없음"; p.Reason != want {
		t.Errorf("reason = %q, want %q", p.Reason, want)
	}
}

func TestNewConditions(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*report.Report)
		ok     bool
	}{
		"all_met":             {func(*report.Report) {}, true},
		"notes_at_limit":      {func(r *report.Report) { r.Notes.Size = 65536 }, true},
		"verdict_fail":        {func(r *report.Report) { r.Verdict = run.Fail }, false},
		"verdict_undecidable": {func(r *report.Report) { r.Verdict = run.Undecidable }, false},
		"version_unchecked":   {func(r *report.Report) { r.Expect.VersionChecked = false }, false},
		"no_digest":           {func(r *report.Report) { r.Expect.ImageDigest = "" }, false},
		"digest_no_prefix":    {func(r *report.Report) { r.Expect.ImageDigest = digest }, false},
		"digest_short":        {func(r *report.Report) { r.Expect.ImageDigest = "sha256:abc" }, false},
		"no_config_sha":       {func(r *report.Report) { r.Expect.ConfigSHA = "" }, false},
		"config_sha_branch":   {func(r *report.Report) { r.Expect.ConfigSHA = "main" }, false},
		"no_notes":            {func(r *report.Report) { r.Notes = nil }, false},
		"notes_too_big":       {func(r *report.Report) { r.Notes.Size = 65537 }, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := passed()
			tc.change(&r)
			p, err := New(r, request())
			if tc.ok {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, ErrNotEligible) {
				t.Errorf("err = %v, want ErrNotEligible", err)
			}
			if p.ActionType != "" {
				t.Errorf("제안이 만들어짐: %+v", p)
			}
		})
	}
}

func TestNewRejectsRequest(t *testing.T) {
	for name, change := range map[string]func(*Request){
		"no_service":           func(r *Request) { r.Service = "" },
		"service_without_type": func(r *Request) { r.Service = "demo" },
		"service_empty_key":    func(r *Request) { r.Service = "service:" },
		"service_control":      func(r *Request) { r.Service = "service:a\nb" },
		"service_too_long":     func(r *Request) { r.Service = "service:" + strings.Repeat("a", 1017) },
		"check_run_wrong_type": func(r *Request) { r.CheckRun = "service:demo" },
		"check_run_bad_utf8":   func(r *Request) { r.CheckRun = "check_run:\xff" },
		"no_from_env":          func(r *Request) { r.FromEnv = "" },
		"no_to_env":            func(r *Request) { r.ToEnv = "" },
		"env_control":          func(r *Request) { r.ToEnv = "prod\t" },
		"same_env":             func(r *Request) { r.ToEnv = r.FromEnv },
	} {
		t.Run(name, func(t *testing.T) {
			req := request()
			change(&req)
			if err := req.Check(); err == nil {
				t.Error("Check가 받음")
			}
			if _, err := New(passed(), req); err == nil || errors.Is(err, ErrNotEligible) {
				t.Errorf("err = %v, 인자 오류여야 함", err)
			}
		})
	}
	longest := request()
	longest.Service = "service:" + strings.Repeat("a", 1016)
	if err := longest.Check(); err != nil {
		t.Errorf("1024바이트: %v", err)
	}
}
