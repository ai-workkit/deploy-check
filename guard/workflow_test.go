package guard

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

const workflowFile = "../.github/workflows/expect-guard.yml"

type workflow struct {
	Name        string                   `yaml:"name"`
	On          map[string]workflowEvent `yaml:"on"`
	Permissions map[string]string        `yaml:"permissions"`
	Jobs        map[string]workflowJob   `yaml:"jobs"`
}

type workflowEvent struct {
	Types []string `yaml:"types"`
}

type workflowJob struct {
	Name           string            `yaml:"name"`
	RunsOn         string            `yaml:"runs-on"`
	TimeoutMinutes int               `yaml:"timeout-minutes"`
	Permissions    map[string]string `yaml:"permissions"`
	Steps          []workflowStep    `yaml:"steps"`
}

type workflowStep struct {
	Name string            `yaml:"name"`
	Uses string            `yaml:"uses"`
	With map[string]string `yaml:"with"`
	Env  map[string]string `yaml:"env"`
	Run  string            `yaml:"run"`
}

// readWorkflow는 모르는 필드를 거부한다. 검사를 건너뛰게 하는 if나 continue-on-error가 들어오면 실패한다.
func readWorkflow(t *testing.T) (workflow, workflowJob) {
	t.Helper()
	data, err := os.ReadFile(workflowFile)
	if err != nil {
		t.Fatal(err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var w workflow
	if err := dec.Decode(&w); err != nil {
		t.Fatal(err)
	}
	var rest any
	if err := dec.Decode(&rest); !errors.Is(err, io.EOF) {
		t.Fatalf("YAML 문서는 하나여야 함: %v", err)
	}
	if len(w.Jobs) != 1 {
		t.Fatalf("job %d개, 1개여야 함", len(w.Jobs))
	}
	return w, w.Jobs["guard"]
}

func TestExpectGuardWorkflow(t *testing.T) {
	w, job := readWorkflow(t)

	// PR이 바꾼 검사 코드가 자기 PR을 판정하지 못하게 base의 코드를 실행한다.
	t.Run("base_checkout", func(t *testing.T) {
		if len(job.Steps) == 0 || !strings.HasPrefix(job.Steps[0].Uses, "actions/checkout@") {
			t.Fatal("첫 단계가 actions/checkout이 아님")
		}
		want := map[string]string{
			"ref":                 "${{ github.event.pull_request.base.ref }}",
			"fetch-depth":         "0", // merge-base 계산에 전체 이력이 필요함
			"persist-credentials": "false",
		}
		if got := job.Steps[0].With; !maps.Equal(got, want) {
			t.Errorf("checkout with = %v, want %v", got, want)
		}
		var runs []string
		for _, s := range job.Steps[1:] {
			if s.Uses != "" && !strings.HasPrefix(s.Uses, "actions/setup-go@") {
				t.Errorf("허용하지 않은 action %q", s.Uses)
			}
			if s.Run != "" {
				runs = append(runs, strings.TrimSpace(s.Run))
			}
		}
		// head는 커밋 객체만 받는다. checkout, merge 같은 명령이 끼면 head의 코드를 실행하게 된다.
		wantRuns := []string{
			`git fetch --no-tags origin "refs/pull/${PR_NUMBER}/head"`,
			`go run ./cmd/deploycheck expect-guard --repo "$GITHUB_REPOSITORY" --pr "$PR_NUMBER" --head "$HEAD_SHA" --summary "$GITHUB_STEP_SUMMARY"`,
		}
		if !slices.Equal(runs, wantRuns) {
			t.Errorf("run 단계 = %q, want %q", runs, wantRuns)
		}
	})

	t.Run("permissions", func(t *testing.T) {
		if w.Permissions == nil || len(w.Permissions) != 0 {
			t.Errorf("워크플로 permissions = %v, 빈 값 {}이어야 함", w.Permissions)
		}
		want := map[string]string{"contents": "read", "pull-requests": "read"}
		if !maps.Equal(job.Permissions, want) {
			t.Errorf("job permissions = %v, want %v", job.Permissions, want)
		}
	})

	// 라벨을 달거나 떼도 다시 판정해야 한다. pull_request_target은 쓰지 않는다.
	t.Run("events", func(t *testing.T) {
		if len(w.On) != 1 {
			t.Errorf("이벤트 = %v, pull_request 하나여야 함", w.On)
		}
		want := []string{"opened", "synchronize", "reopened", "labeled", "unlabeled"}
		if got := w.On["pull_request"].Types; !slices.Equal(got, want) {
			t.Errorf("pull_request types = %q, want %q", got, want)
		}
	})

	t.Run("inputs", func(t *testing.T) {
		if len(job.Steps) == 0 {
			t.Fatal("단계가 없음")
		}
		want := map[string]string{
			"GITHUB_TOKEN": "${{ github.token }}",
			"PR_NUMBER":    "${{ github.event.pull_request.number }}",
			"HEAD_SHA":     "${{ github.event.pull_request.head.sha }}",
		}
		if got := job.Steps[len(job.Steps)-1].Env; !maps.Equal(got, want) {
			t.Errorf("확인 단계 env = %v, want %v", got, want)
		}
	})
}
