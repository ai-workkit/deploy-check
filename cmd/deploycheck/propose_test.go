package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// proposalInputs는 제안할 수 있는 통과 결과다. replace의 짝은 result.json에서 바꾼다.
func proposalInputs(t *testing.T, replace ...string) string {
	t.Helper()
	dir := t.TempDir()
	result := strings.NewReplacer(replace...).Replace(`{"schema_version":1,"service":"demo","target_version":"v2",` +
		`"suite_digest":"sha256:0","expected_source":"human","verdict":"pass","version_checked":true,` +
		`"files":[{"name":"a.hurl","verdict":"pass"}],` +
		`"image_digest":"sha256:` + strings.Repeat("d", 64) + `","config_sha":"` + strings.Repeat("c", 40) + `"}`)
	for name, content := range map[string]string{
		"result.json": result,
		"notes.json":  `{"schema_version":1,"service":"demo","target_version":"v2"}`,
		"notes.md":    "# 노트\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func writeReport(t *testing.T, dir string, want int) {
	t.Helper()
	if code, _, stderr := runDispatch([]string{"report", "--out", dir}); code != want {
		t.Fatalf("report: code = %d, stderr = %q", code, stderr)
	}
}

func proposeArgs(dir string, extra ...string) []string {
	return append([]string{"propose", "--service", "service:demo", "--check-run", "check_run:1",
		"--from-env", "dev", "--to-env", "prod",
		"--bot-version", "0.2.0", "--trigger", "human", "--data-scope", "internal", "--out", dir}, extra...)
}

func exists(t *testing.T, dir, name string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, name))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

func TestProposeCommand(t *testing.T) {
	dir := proposalInputs(t)
	writeReport(t, dir, exitPass)
	code, stdout, stderr := runDispatch(proposeArgs(dir))
	if code != exitPass || stdout != "propose: promote_deploy\n" || stderr != "" {
		t.Fatalf("code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	info, err := os.Stat(filepath.Join(dir, "proposal.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("권한 = %v", info.Mode())
	}
	data, err := os.ReadFile(filepath.Join(dir, "proposal.json"))
	if err != nil {
		t.Fatal(err)
	}
	var p map[string]any
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	reason := "기대값 1개 파일 통과, 3자 비교 없음"
	if p["action_type"] != "promote_deploy" || p["bound_sha"] != strings.Repeat("c", 40) || p["reason"] != reason {
		t.Errorf("proposal = %s", data)
	}
	_, span := lastSpan(t, dir)
	for k, want := range map[string]any{
		"bot.execution_status": "success", "bot.deploy_check.kind": "proposal", "bot.deploy_check.verdict": "pass",
		"bot.deploy_check.proposed": true, "bot.task_key": "demo@v2",
		"bot.expected_source": "human", "bot.rule_version": "sha256:0",
		"bot.proposed_action": `{"action":"promote_deploy","target":"service:demo","reason":"` + reason + `"}`,
	} {
		if span[k] != want {
			t.Errorf("%s = %v, want %v", k, span[k], want)
		}
	}
}

// 조건에 맞지 않으면 이전 제안까지 지우고 span에도 제안을 남기지 않는다.
func TestProposeCommandNotEligible(t *testing.T) {
	for name, tc := range map[string]struct {
		replace []string
		report  int
		code    int
		status  string
	}{
		"fail": {[]string{`"verdict":"pass","version`, `"verdict":"fail","version`}, exitFail, exitFail, "success"},
		"undecidable": {[]string{`"verdict":"pass","version`, `"verdict":"undecidable","reason":"timeout","version`},
			exitUndecidable, exitUndecidable, "undecidable"},
		"version_unchecked": {[]string{`"version_checked":true`, `"version_checked":false`}, exitPass, exitFail, "success"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := proposalInputs(t, tc.replace...)
			writeReport(t, dir, tc.report)
			if err := os.WriteFile(filepath.Join(dir, "proposal.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			code, stdout, stderr := runDispatch(proposeArgs(dir))
			if code != tc.code || !strings.HasPrefix(stdout, "propose: not written") || stderr == "" {
				t.Errorf("code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
			}
			if exists(t, dir, "proposal.json") {
				t.Error("proposal.json이 있음")
			}
			_, span := lastSpan(t, dir)
			if span["bot.proposed_action"] != nil || span["bot.deploy_check.proposed"] != false ||
				span["bot.execution_status"] != tc.status {
				t.Errorf("span = %v", span)
			}
		})
	}
}

// report.json을 만든 뒤 결과 파일이 바뀌면 이전 통과로 제안하지 않는다.
func TestProposeCommandStaleReport(t *testing.T) {
	for name, change := range map[string]struct{ file, content string }{
		"compare_failed": {"compare.json", `{"schema_version":1,"service":"demo","target_version":"v2","verdict":"fail"}`},
		"notes_edited":   {"notes.md", "# 다른 노트\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := proposalInputs(t)
			writeReport(t, dir, exitPass)
			if err := os.WriteFile(filepath.Join(dir, change.file), []byte(change.content), 0o600); err != nil {
				t.Fatal(err)
			}
			code, _, stderr := runDispatch(proposeArgs(dir))
			if code != exitUsage || !strings.Contains(stderr, "report.json") {
				t.Errorf("code = %d, stderr = %q", code, stderr)
			}
			if exists(t, dir, "proposal.json") {
				t.Error("proposal.json이 있음")
			}
		})
	}
}

func TestProposeCommandErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		extra []string
		code  int
	}{
		"argument":     {[]string{"extra"}, exitUsage},
		"unknown_flag": {[]string{"--nope"}, exitUsage},
		"service":      {[]string{"--service", "demo"}, exitUsage},
		"same_env":     {[]string{"--to-env", "dev"}, exitUsage},
		"trigger":      {[]string{"--trigger", "x"}, exitUsage},
		"data_scope":   {[]string{"--data-scope", "customer"}, exitUsage},
	} {
		t.Run(name, func(t *testing.T) {
			dir := proposalInputs(t)
			writeReport(t, dir, exitPass)
			if err := os.WriteFile(filepath.Join(dir, "proposal.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			if code, _, stderr := runDispatch(proposeArgs(dir, tc.extra...)); code != tc.code {
				t.Errorf("code = %d, stderr = %q", code, stderr)
			}
			if exists(t, dir, "proposal.json") || exists(t, dir, "spans.jsonl") {
				t.Error("제안이나 span이 있음")
			}
		})
	}
	t.Run("no_report", func(t *testing.T) {
		if code, _, stderr := runDispatch(proposeArgs(proposalInputs(t))); code != exitUsage {
			t.Errorf("code = %d, stderr = %q", code, stderr)
		}
	})
	t.Run("span", func(t *testing.T) {
		dir := proposalInputs(t)
		writeReport(t, dir, exitPass)
		if err := os.Mkdir(filepath.Join(dir, "spans.jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}
		if code, stdout, _ := runDispatch(proposeArgs(dir)); code != exitRecord || stdout != "" {
			t.Errorf("code = %d, stdout = %q", code, stdout)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		want := []string{"notes.json", "notes.md", "report.json", "result.json", "spans.jsonl"}
		if slices.Sort(names); !reflect.DeepEqual(names, want) {
			t.Errorf("파일 = %v, want %v", names, want)
		}
	})
}

func TestProposeCommandHelpKeepsProposal(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "proposal.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runDispatch([]string{"propose", "--out", dir, "-h"}); code != exitUsage || !exists(t, dir, "proposal.json") {
		t.Errorf("code = %d", code)
	}
}

// 제안의 근거를 새로 쓰는 명령은 실패하더라도 이전 제안을 지운다.
func TestCommandsRemoveProposal(t *testing.T) {
	for name, args := range map[string][]string{
		"report":    {"report"},
		"compare":   {"compare"},
		"notes":     {"notes"},
		"summarize": {"summarize", "--notes", "missing", "--response", "missing"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "proposal.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			if code, _, stderr := runDispatch(append(args, "--out", dir)); code != exitUsage {
				t.Errorf("code = %d, stderr = %q", code, stderr)
			}
			if exists(t, dir, "proposal.json") {
				t.Error("proposal.json이 남음")
			}
		})
	}
}
