// Package rollback은 새 버전을 배포한 뒤 옛 버전으로 되돌려도 되는지 실행별 DB에서 확인한다.
// 배포와 롤백은 하지 않는다. 버리는 DB와 이 기계에 띄운 프로그램만 쓴다.
package rollback

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/ai-workkit/deploy-check/compare"
	"github.com/ai-workkit/deploy-check/isolate"
	"github.com/ai-workkit/deploy-check/run"
	"github.com/ai-workkit/deploy-check/rundb"
	"github.com/ai-workkit/deploy-check/runid"
)

const (
	maxRepeat = 10
	// exitWait은 요청이 실패한 뒤 프로그램이 죽은 것인지 기다려 보는 시간이다.
	exitWait = time.Second
)

// Config는 확인 한 번의 입력이다.
type Config struct {
	OldVersion, TargetVersion string
	Old, New                  []string // 프로그램과 인자
	Requests                  compare.Requests
	Migrations                []Migration
	Stores                    []string // 두 버전이 함께 쓰는 저장소
	Repeat                    int      // 단계마다 요청 목록을 보내는 횟수. 1~10
	Timeout                   time.Duration
	AdminURL, RunURL          string
	Template                  string // 옛 버전의 스키마. 테이블 소유자는 실행 계정이어야 이전을 적용할 수 있다
}

func (c Config) check() error {
	input := func(format string, args ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{run.ErrInput}, args...)...)
	}
	if err := isolate.CheckDatabase(c.AdminURL, c.RunURL, c.Template); err != nil {
		return err
	}
	known := []string{Postgres, Cache, Queue}
	for i, s := range c.Stores {
		if !slices.Contains(known, s) || slices.Contains(c.Stores[:i], s) {
			return input("stores는 %v를 한 번씩만 씀: %q", known, s)
		}
	}
	writes := func(r compare.Request) bool { return !reads(r) }
	switch {
	case !slices.Contains(c.Stores, Postgres):
		return input("stores에 postgres가 필요함")
	case c.OldVersion == "" || c.TargetVersion == "":
		return input("old-version과 target-version이 필요함")
	case len(c.Old) == 0 || c.Old[0] == "" || len(c.New) == 0 || c.New[0] == "":
		return input("옛 버전과 새 버전의 프로그램이 필요함")
	case slices.Equal(c.Old, c.New) != (c.OldVersion == c.TargetVersion):
		// 같은 프로그램을 두 번 준 실수는 늘 통과로 끝난다.
		return input("두 버전의 이름이 같을 때만 프로그램과 인자가 같아야 함")
	case !slices.ContainsFunc(c.Requests.Items, writes) || !slices.ContainsFunc(c.Requests.Items, reads):
		return input("요청에 쓰기와 읽기(GET, HEAD)가 하나씩은 있어야 함")
	case c.Repeat < 1 || c.Repeat > maxRepeat:
		return input("repeat는 1~%d이어야 함", maxRepeat)
	case c.Timeout <= 0 || c.Timeout > isolate.MaxTimeout:
		return input("timeout은 0보다 크고 %s 이하여야 함", isolate.MaxTimeout)
	}
	return nil
}

// Run은 옛 버전만 쓰는 대조 실행을 두 번 하고 같은 순서로 새 버전을 섞은 실행과 견준다. 실행마다 DB를 따로 쓴다.
// 오류는 run.ErrInput만 돌려주고 나머지 실패는 판정으로 나온다.
func Run(ctx context.Context, c Config) (Report, error) {
	var admin *rundb.Admin
	defer func() {
		if admin == nil {
			return
		}
		if err := admin.Close(context.WithoutCancel(ctx)); err != nil {
			log.Print(err)
		}
	}()
	r := runner{
		create: func(ctx context.Context) (rundb.Name, error) {
			if admin == nil {
				opened, err := rundb.Open(ctx, c.AdminURL)
				if err != nil {
					return "", err
				}
				admin = opened
			}
			id, err := runid.New()
			if err != nil {
				return "", err
			}
			return admin.Create(ctx, c.Template, id)
		},
		drop:    func(ctx context.Context, n rundb.Name) error { return admin.Drop(ctx, n) },
		url:     func(n rundb.Name) (string, error) { return rundb.RunURL(c.RunURL, n) },
		migrate: migrate,
	}
	return r.run(ctx, c)
}

// runner의 DB 작업은 테스트에서 바꿔 끼운다.
type runner struct {
	create  func(context.Context) (rundb.Name, error)
	drop    func(context.Context, rundb.Name) error
	url     func(rundb.Name) (string, error)
	migrate func(context.Context, string, []Migration) error
}

func (r runner) run(ctx context.Context, c Config) (Report, error) {
	if err := c.check(); err != nil {
		return Report{}, err
	}
	report := Report{
		SchemaVersion: 1, Service: c.Requests.Service, OldVersion: c.OldVersion, TargetVersion: c.TargetVersion,
		RequestsDigest: c.Requests.Digest, Migrations: append([]Migration{}, c.Migrations...),
		Repeat: c.Repeat, StartedAt: time.Now().UTC(),
	}
	runCtx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	control := c
	control.New, control.Migrations = c.Old, nil
	var traces [3]trace
	for i, config := range []Config{control, control, c} {
		var cleanup error
		traces[i], cleanup = r.play(runCtx, config)
		if cleanup != nil {
			report.CleanupErrors = append(report.CleanupErrors, cleanup.Error())
		}
		if traces[i].halt != nil {
			break
		}
	}
	o := judge(c.Requests.Items, traces[0], traces[1], traces[2])
	// 상한이나 취소로 끊긴 실행은 프로그램의 잘못과 구분한다. 그 전에 나온 깨진 증거는 그대로 둔다.
	if runCtx.Err() != nil && o.verdict == run.Undecidable {
		o.reason = run.Timeout
		if ctx.Err() != nil {
			o.reason = run.Cancelled
		}
	}
	report.Checks, report.Detail = o.checks, o.detail
	report.Verdict, report.Reason = o.verdict, o.reason
	report.Stores = []StoreResult{{Postgres, o.verdict, o.reason}}
	for _, s := range []string{Cache, Queue} {
		if !slices.Contains(c.Stores, s) {
			continue
		}
		report.Stores = append(report.Stores, StoreResult{s, run.Undecidable, run.StoreUnsupported})
		if report.Verdict == run.Pass {
			report.Verdict, report.Reason = run.Undecidable, run.StoreUnsupported
		}
	}
	report.FinishedAt = time.Now().UTC()
	return report, nil
}

// slot은 실행에서 프로그램이 맡은 자리다. 대조 실행은 두 자리에 모두 옛 버전을 띄운다.
type slot string

const (
	oldSlot slot = "old"
	newSlot slot = "new"
)

type key struct {
	phase   Phase
	version slot
	request int
}

// trace는 실행 하나가 받은 응답이다. 값은 보낸 순서다.
type trace struct {
	responses map[key][]compare.Response
	halt      *halt
}

// halt는 실행 하나를 끝까지 하지 못한 까닭이다.
type halt struct {
	reason run.Reason
	detail string
	check  *Check // 요청이 실패해 멈췄을 때
	broken bool   // 이전한 뒤에 옛 버전이 스스로 끝남
}

// play는 DB 하나를 만들어 세 단계를 차례로 실행하고 지운다.
func (r runner) play(ctx context.Context, c Config) (t trace, cleanup error) {
	t.responses = map[key][]compare.Response{}
	stop := func(reason run.Reason, what string, err error) (trace, error) {
		t.halt = &halt{reason: reason, detail: what + ": " + err.Error()}
		return t, nil
	}
	name, err := r.create(ctx)
	if err != nil {
		return stop(run.DBCreate, "DB 생성", err)
	}
	defer func() {
		dropCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), isolate.DropLimit)
		defer cancel()
		if err := r.drop(dropCtx, name); err != nil {
			cleanup = fmt.Errorf("DB %s 삭제 실패: %w", name, err)
		}
	}()
	url, err := r.url(name)
	if err != nil {
		return stop(run.TargetStart, "접속 URL", err)
	}

	client := compare.NewClient()
	send := func(phase Phase, version slot, p *program, i int) bool {
		req := c.Requests.Items[i]
		res, err := compare.Send(ctx, client, p.target, req)
		if err == nil {
			k := key{phase, version, i}
			t.responses[k] = append(t.responses[k], res)
			return true
		}
		t.halt = haltedRequest(phase, version, req, err, ctx.Err() == nil && p.exits())
		return false
	}

	old, err := launch(ctx, c.Old, url)
	if err != nil {
		return stop(run.TargetStart, "옛 버전 시작", err)
	}
	defer old.stop()
	for range c.Repeat {
		for i := range c.Requests.Items {
			if !send(Seed, oldSlot, old, i) {
				return t, nil
			}
		}
	}
	// 배포 중에는 옛 버전이 떠 있는 채로 이전이 적용된다.
	if len(c.Migrations) > 0 {
		if err := r.migrate(ctx, url, c.Migrations); err != nil {
			return stop(run.MigrationFailed, "DB 이전", err)
		}
	}
	fresh, err := launch(ctx, c.New, url)
	if err != nil {
		return stop(run.TargetStart, "새 버전 시작", err)
	}
	defer fresh.stop()
	for range c.Repeat {
		for i := range c.Requests.Items {
			// 읽기는 두 버전이 사이에 쓰기 없이 같은 DB를 읽는다. judge의 broken이 이 순서에 기댄다.
			if !send(Mixed, newSlot, fresh, i) || !send(Mixed, oldSlot, old, i) {
				return t, nil
			}
		}
	}
	// 되돌린 배포는 옛 버전을 새로 띄운다. 시작할 때 읽는 값도 확인하도록 떠 있던 것을 다시 쓰지 않는다.
	fresh.stop()
	old.stop()
	restored, err := launch(ctx, c.Old, url)
	if err != nil {
		t, _ := stop(run.TargetStart, "옛 버전 재시작", err)
		t.halt.broken = errors.Is(err, errExited)
		return t, nil
	}
	defer restored.stop()
	for range c.Repeat {
		for i := range c.Requests.Items {
			if !send(Restore, oldSlot, restored, i) {
				return t, nil
			}
		}
	}
	return t, nil
}

// haltedRequest는 응답을 받지 못한 요청의 멈춤이다. exited는 그 프로그램이 스스로 끝났는지다.
func haltedRequest(phase Phase, version slot, req compare.Request, err error, exited bool) *halt {
	h := &halt{check: &Check{phase, version, compare.Failure(req, err)}}
	h.detail = fmt.Sprintf("%s 단계 %s 버전의 %s 요청 실패", phase, version, req.Name)
	if exited {
		h.detail += ". 프로그램이 스스로 끝남"
	}
	switch {
	case version == newSlot:
		h.check.Reason = run.NewVersionError
	case exited && phase != Seed:
		h.broken = true
		h.check.Verdict, h.check.Reason = run.Fail, ""
	}
	h.reason = h.check.Reason
	return h
}

// errExited는 프로그램이 주소를 알리기 전에 스스로 끝났다는 오류다.
var errExited = errors.New("주소를 알리기 전에 프로그램이 끝남")

// program은 띄운 대상과 그 주소다.
type program struct {
	process *isolate.Process
	target  string
	stopped bool
}

func launch(ctx context.Context, command []string, url string) (*program, error) {
	p, err := isolate.Start(command[0], command[1:], url)
	if err != nil {
		return nil, err
	}
	out := &program{process: p}
	addr, err := p.Address(ctx, isolate.StartWait)
	if err != nil {
		if ctx.Err() == nil && out.exits() {
			err = errExited
		}
		out.stop()
		return nil, err
	}
	out.target = "http://" + addr
	return out, nil
}

// exits는 프로그램이 스스로 끝났는지 잠깐 기다려 본다.
func (p *program) exits() bool {
	select {
	case <-p.process.Exited():
		return true
	case <-time.After(exitWait):
		return false
	}
}

func (p *program) stop() {
	if !p.stopped {
		p.stopped = true
		p.process.Stop(isolate.StopGrace)
	}
}
