package deployverify

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/deploy-check/run"
)

func TestParseTask(t *testing.T) {
	data, err := os.ReadFile("testdata/task.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Run("unknown_field", func(t *testing.T) {
		task, err := ParseTask(data)
		if err != nil || task.ID != "task-1" || task.EventRef != "events/1" || task.Deadline.Year() != 2099 {
			t.Errorf("task = %+v, err = %v", task, err)
		}
	})
	for name, edit := range map[string][2]string{
		"other_bot":      {`"deploy-verify"`, `"review-bot"`},
		"customer_data":  {`"internal"`, `"customer"`},
		"trigger":        {`"bot",`, `"cron",`},
		"no_task_id":     {`"task-1"`, `""`},
		"no_bot_version": {`"0.2.0"`, `""`},
		"no_deadline":    {`"deadline"`, `"x_deadline"`},
		"no_event_ref":   {`"events/1"`, `""`},
		"event_source":   {`"github"`, `"schedule"`},
		"event_type":     {`"push"`, `"pull_request"`},
		"string_ref":     {`"event_ref": {`, `"event_ref": "events/1", "x": {`},
		"broken":         {`{`, `[`},
	} {
		t.Run(name, func(t *testing.T) {
			body := strings.Replace(string(data), edit[0], edit[1], 1)
			if _, err := ParseTask([]byte(body)); !errors.Is(err, run.ErrInput) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

// testdata/runtime-task.json은 bot-runtime ae2532d의 task.FromEvent가 push 이벤트로 만든 작업이다.
func TestParseTask_RuntimeTask(t *testing.T) {
	data, err := os.ReadFile("testdata/runtime-task.json")
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseTask(data)
	if err != nil {
		t.Fatal(err)
	}
	// bot-runtime의 handler/deployverify가 같은 작업으로 채우는 값이다. Deadline은 거기서 정리 시간 1분을 뺀다.
	want := Task{
		ID: "deploy-verify:github:delivery-1", BotID: "deploy-verify", BotVersion: "0123456789abcdef",
		Trigger: "interject", DataScope: "internal", EventRef: "delivery-1",
		Deadline: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	if got != want {
		t.Errorf("ParseTask = %+v, 기대값 %+v", got, want)
	}

	s := newSetup(t)
	s.task = got
	s.handle(t)
	// RunID는 같은 작업을 bot-runtime의 처리기로 실행해 얻은 demo의 값이다.
	if len(s.jobs.configs) == 0 || s.jobs.configs[0].RunID != "652814c227687a53" {
		t.Errorf("Job = %+v", s.jobs.configs)
	}
}
