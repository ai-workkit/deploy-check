package rollback

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ai-workkit/deploy-check/compare"
	"github.com/ai-workkit/deploy-check/run"
	"github.com/ai-workkit/deploy-check/rundb"
)

// TestMain은 "fake-target <mode>"로 다시 실행되면 대상 프로그램 흉내를 낸다.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "fake-target" {
		os.Exit(fakeTarget(os.Args[2]))
	}
	os.Exit(m.Run())
}

// fakeTarget은 DATABASE_URL이 가리키는 파일에 값을 한 줄씩 저장한다. old는 정수만 읽고 나머지는 그것을 바꾼 것이다.
func fakeTarget(mode string) int {
	path := os.Getenv("DATABASE_URL")
	load := func() (values []int, err error) {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(string(data)) {
			line = strings.TrimSpace(line)
			if mode == "words" && line == "two" {
				line = "2"
			}
			n, err := strconv.Atoi(line)
			if err != nil {
				return nil, err
			}
			if mode == "cents" {
				n /= 100
			}
			values = append(values, n)
		}
		return values, nil
	}
	if _, err := load(); mode == "exit-at-start" || mode == "old-strict-start" && err != nil {
		return 1
	}
	answer := func(w http.ResponseWriter, status int, body map[string]any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /values", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ N int }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.N <= 0 {
			answer(w, http.StatusUnprocessableEntity, map[string]any{"error": "n"})
			return
		}
		line := strconv.Itoa(in.N)
		switch mode {
		case "old-checks-before-write":
			if _, err := load(); err != nil {
				answer(w, http.StatusInternalServerError, map[string]any{"error": "read"})
				return
			}
		case "refuse":
			answer(w, http.StatusInternalServerError, map[string]any{"error": "new"})
			return
		case "exit-at-write":
			os.Exit(1)
		case "words":
			line = "two"
		case "cents":
			line = strconv.Itoa(in.N * 100)
		case "plus-one":
			line = strconv.Itoa(in.N + 1)
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			_, err = fmt.Fprintln(f, line)
			err = errors.Join(err, f.Close())
		}
		if err != nil {
			os.Exit(1)
		}
		answer(w, http.StatusCreated, map[string]any{"n": in.N})
	})
	mux.HandleFunc("GET /values", func(w http.ResponseWriter, _ *http.Request) {
		values, err := load()
		if err != nil {
			if mode == "old-crash" {
				os.Exit(1)
			}
			answer(w, http.StatusInternalServerError, map[string]any{"error": "read"})
			return
		}
		body := map[string]any{"values": values, "total": len(values)}
		if mode == "old-third-db" && filepath.Base(path) == "db-2" {
			body["total"] = -1
		}
		if mode == "more-fields" {
			body["version"] = 2
		}
		answer(w, http.StatusOK, body)
	})
	mux.HandleFunc("GET /broken", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusInternalServerError, map[string]any{"error": "always"})
	})
	mux.HandleFunc("GET /pid", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, "pid %d", os.Getpid())
	})
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 1
	}
	fmt.Println("listening " + ln.Addr().String())
	go func() { _ = http.Serve(ln, mux) }() //nolint:gosec // 테스트가 끝나면 신호로 끝나는 대상
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	<-term
	return 0
}

// database는 실행별 DB 자리에 파일을 만든다.
type database struct {
	dir              string
	created, dropped []rundb.Name
	createErr        error
	dropErr          error
	migrateErr       error
}

func (d *database) runner() runner {
	path := func(n rundb.Name) string { return filepath.Join(d.dir, string(n)) }
	return runner{
		create: func(context.Context) (rundb.Name, error) {
			if d.createErr != nil {
				return "", d.createErr
			}
			n := rundb.Name(fmt.Sprintf("db-%d", len(d.created)))
			d.created = append(d.created, n)
			return n, os.WriteFile(path(n), nil, 0o600)
		},
		drop: func(ctx context.Context, n rundb.Name) error {
			d.dropped = append(d.dropped, n)
			return errors.Join(d.dropErr, ctx.Err())
		},
		url: func(n rundb.Name) (string, error) { return path(n), nil },
		// 있던 값을 100배로 바꾸는 이전이다.
		migrate: func(_ context.Context, url string, _ []Migration) error {
			if d.migrateErr != nil {
				return d.migrateErr
			}
			data, err := os.ReadFile(url)
			if err != nil {
				return err
			}
			return os.WriteFile(url, []byte(strings.ReplaceAll(string(data), "\n", "00\n")), 0o600)
		},
	}
}

func config(t *testing.T, before, after string) Config {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Config{
		OldVersion: "v1", TargetVersion: "v2",
		Old: []string{self, "fake-target", before}, New: []string{self, "fake-target", after},
		Requests: compare.Requests{Service: "fake", Digest: "sha256:abc", Items: []compare.Request{
			{Name: "add", Method: http.MethodPost, Path: "/values", Body: []byte(`{"n":2}`)},
			{Name: "list", Method: http.MethodGet, Path: "/values"},
		}},
		Stores: []string{Postgres}, Repeat: 2, Timeout: time.Minute,
		AdminURL: "postgres://dc_admin@127.0.0.1:1/postgres", RunURL: "postgres://dc_run@127.0.0.1:1/postgres",
		Template: "demo_template",
	}
}

func execute(t *testing.T, d *database, c Config) Report {
	t.Helper()
	d.dir = t.TempDir()
	report, err := d.runner().run(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(d.created, d.dropped) {
		t.Errorf("만든 DB %v, 지운 DB %v", d.created, d.dropped)
	}
	return report
}

func wantVerdict(t *testing.T, r Report, verdict run.Verdict, reason run.Reason) {
	t.Helper()
	if r.Verdict != verdict || r.Reason != reason {
		data, _ := json.MarshalIndent(r, "", " ")
		t.Fatalf("%s (%s), 원하는 값 %s (%s)\n%s", r.Verdict, r.Reason, verdict, reason, data)
	}
}

func TestRunVerdicts(t *testing.T) {
	scale := []Migration{{Path: "scale.sql"}}
	for name, tc := range map[string]struct {
		before, after string
		migrations    []Migration
		verdict       run.Verdict
		reason        run.Reason
	}{
		"응답에 필드만 더함":       {"old", "more-fields", nil, run.Pass, ""},
		"옛 버전이 못 읽는 값":     {"old", "words", nil, run.Fail, ""},
		"못 읽는 값에 옛 버전이 죽음": {"old-crash", "words", nil, run.Fail, ""},
		"옛 버전이 틀리게 읽는 값":   {"old", "cents", scale, run.Fail, ""},
		"두 버전 모두 다르게 읽는 값": {"old", "plus-one", nil, run.Undecidable, run.DataChanged},
		"바꾸기 전부터 다른 응답":    {"old-third-db", "more-fields", nil, run.Undecidable, run.BaselineNoisy},
		"새 버전의 쓰기 실패":      {"old", "refuse", nil, run.Undecidable, run.NewVersionError},
		"새 버전이 죽음":         {"old", "exit-at-write", nil, run.Undecidable, run.NewVersionError},
		"새 버전이 뜨지 않음":      {"old", "exit-at-start", nil, run.Undecidable, run.TargetStart},
		"대조 실행의 옛 버전이 안 뜸": {"exit-at-start", "old", nil, run.Undecidable, run.TargetStart},
	} {
		t.Run(name, func(t *testing.T) {
			c := config(t, tc.before, tc.after)
			c.Migrations = tc.migrations
			r := execute(t, &database{}, c)
			wantVerdict(t, r, tc.verdict, tc.reason)
			if r.Stores[0] != (StoreResult{Postgres, tc.verdict, tc.reason}) || len(r.Stores) != 1 {
				t.Errorf("stores = %+v", r.Stores)
			}
		})
	}
}

// 같은 버전끼리는 단계와 요청이 모두 통과하고, 단계마다 두 자리가 정해진 순서로 나온다.
func TestRunSameVersion(t *testing.T) {
	c := config(t, "old", "old")
	c.TargetVersion = c.OldVersion
	r := execute(t, &database{}, c)
	wantVerdict(t, r, run.Pass, "")
	var got []string
	for _, k := range r.Checks {
		got = append(got, fmt.Sprintf("%s %s %s %s", k.Phase, k.Version, k.Name, k.Verdict))
	}
	want := []string{
		"seed old add pass", "seed old list pass",
		"mixed new add pass", "mixed old add pass", "mixed new list pass", "mixed old list pass",
		"restore old add pass", "restore old list pass",
	}
	if !slices.Equal(got, want) {
		t.Errorf("checks = %q", got)
	}
}

// 떠 있던 옛 버전은 답해도, 새로 띄운 옛 버전이 새 값 때문에 시작하지 못하면 되돌릴 수 없다.
func TestRunRestartsOldVersion(t *testing.T) {
	c := config(t, "old-strict-start", "words")
	// 읽기를 마지막 단계 전에 하지 않게 해 시작 실패만 남긴다.
	c.Requests.Items[1].Path = "/none"
	r := execute(t, &database{}, c)
	wantVerdict(t, r, run.Fail, "")
	if !strings.Contains(r.Detail, "옛 버전 재시작") {
		t.Errorf("detail = %q", r.Detail)
	}
}

// 읽기에 드러나지 않아도 옛 버전의 쓰기가 실패하면 되돌릴 수 없다.
func TestRunOldWriteFails(t *testing.T) {
	c := config(t, "old-checks-before-write", "words")
	c.Requests.Items[1].Path = "/none"
	r := execute(t, &database{}, c)
	wantVerdict(t, r, run.Fail, "")
	for _, k := range r.Checks {
		if want := k.Phase != Seed && k.Version == oldSlot && k.Name == "add"; want != (k.Verdict == run.Fail) {
			t.Errorf("%s %s %s: %s", k.Phase, k.Version, k.Name, k.Verdict)
		}
	}
}

func TestRunNotProven(t *testing.T) {
	for name, tc := range map[string]struct {
		edit   func(*Config, *database)
		reason run.Reason
	}{
		"새로 쓴 값이 없음": {func(c *Config, _ *database) { c.Requests.Items[0].Body = []byte(`{"n":0}`) }, run.NoNewData},
		"옛 버전도 실패하는 요청": {func(c *Config, _ *database) {
			c.Requests.Items = append(c.Requests.Items, compare.Request{Name: "broken", Method: http.MethodGet, Path: "/broken"})
		}, run.BaselineNoisy},
		"늘 달라지는 응답": {func(c *Config, _ *database) {
			c.Requests.Items = append(c.Requests.Items, compare.Request{Name: "pid", Method: http.MethodGet, Path: "/pid"})
		}, run.NoComparable},
		"이전 실패": {func(c *Config, d *database) {
			c.Migrations, d.migrateErr = []Migration{{Path: "a.sql"}}, errors.New("SQLSTATE 42601")
		}, run.MigrationFailed},
		"DB 생성 실패": {func(_ *Config, d *database) { d.createErr = errors.New("만들지 못함") }, run.DBCreate},
		"시간 상한":    {func(c *Config, _ *database) { c.Timeout = time.Nanosecond }, run.Timeout},
	} {
		t.Run(name, func(t *testing.T) {
			c, d := config(t, "old", "more-fields"), &database{}
			tc.edit(&c, d)
			wantVerdict(t, execute(t, d, c), run.Undecidable, tc.reason)
		})
	}
}

// 확인하지 못하는 저장소를 쓰면 Postgres가 통과해도 되돌려도 된다고 하지 않는다.
func TestRunUnsupportedStores(t *testing.T) {
	c := config(t, "old", "more-fields")
	c.Stores = []string{Queue, Postgres, Cache}
	r := execute(t, &database{}, c)
	wantVerdict(t, r, run.Undecidable, run.StoreUnsupported)
	want := []StoreResult{
		{Postgres, run.Pass, ""}, {Cache, run.Undecidable, run.StoreUnsupported}, {Queue, run.Undecidable, run.StoreUnsupported},
	}
	if !slices.Equal(r.Stores, want) {
		t.Errorf("stores = %+v", r.Stores)
	}
	c = config(t, "old", "words")
	c.Stores = []string{Postgres, Cache}
	wantVerdict(t, execute(t, &database{}, c), run.Fail, "")
}

func TestRunKeepsVerdictWhenDropFails(t *testing.T) {
	r := execute(t, &database{dropErr: errors.New("사용 중")}, config(t, "old", "more-fields"))
	wantVerdict(t, r, run.Pass, "")
	if len(r.CleanupErrors) != 3 || !strings.Contains(r.CleanupErrors[0], "db-0") {
		t.Errorf("cleanup_errors = %q", r.CleanupErrors)
	}
}

func TestRunCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	d := &database{dir: t.TempDir()}
	r, err := d.runner().run(ctx, config(t, "old", "more-fields"))
	if err != nil {
		t.Fatal(err)
	}
	wantVerdict(t, r, run.Undecidable, run.Cancelled)
}

func TestRunRejectsInput(t *testing.T) {
	for name, edit := range map[string]func(*Config){
		"postgres 없음": func(c *Config) { c.Stores = []string{Cache} },
		"모르는 저장소":     func(c *Config) { c.Stores = []string{Postgres, "redis"} },
		"저장소 중복":      func(c *Config) { c.Stores = []string{Postgres, Postgres} },
		"버전 없음":       func(c *Config) { c.OldVersion = "" },
		"프로그램 없음":     func(c *Config) { c.New = nil },
		"같은 프로그램":     func(c *Config) { c.New = c.Old },
		"같은 버전 이름":    func(c *Config) { c.TargetVersion = c.OldVersion },
		"쓰기 없음":       func(c *Config) { c.Requests.Items = c.Requests.Items[1:] },
		"읽기 없음":       func(c *Config) { c.Requests.Items = c.Requests.Items[:1] },
		"반복 0":        func(c *Config) { c.Repeat = 0 },
		"반복 11":       func(c *Config) { c.Repeat = 11 },
		"상한 31분":      func(c *Config) { c.Timeout = 31 * time.Minute },
		"관리 계정으로 실행":  func(c *Config) { c.RunURL = c.AdminURL },
		"틀린 템플릿 이름":   func(c *Config) { c.Template = "Demo" },
	} {
		t.Run(name, func(t *testing.T) {
			c, d := config(t, "old", "words"), &database{dir: t.TempDir()}
			edit(&c)
			if _, err := d.runner().run(t.Context(), c); !errors.Is(err, run.ErrInput) || len(d.created) != 0 {
				t.Errorf("err = %v, 만든 DB %d개", err, len(d.created))
			}
		})
	}
}

func TestLoadMigrations(t *testing.T) {
	write := func(sql string) string {
		path := filepath.Join(t.TempDir(), "a.sql")
		if err := os.WriteFile(path, []byte(sql), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	up := write("-- +goose Up\nALTER TABLE a ADD b int; -- down payment\n")
	got, err := LoadMigrations([]string{up})
	if err != nil || len(got) != 1 || got[0].Path != up || !strings.HasPrefix(got[0].Digest, "sha256:") || got[0].sql == "" {
		t.Errorf("%+v %v", got, err)
	}
	for _, path := range []string{
		write("SELECT 1;\n-- +goose Down\nSELECT 2;"), write("SELECT 1;\n  -- migrate:down\nSELECT 2;"),
		write("SELECT 1;\n-- +migrate Down\nSELECT 2;"), filepath.Join(t.TempDir(), "none.sql"),
	} {
		if _, err := LoadMigrations([]string{up, path}); !errors.Is(err, run.ErrInput) {
			t.Errorf("%s: %v", path, err)
		}
	}
}
