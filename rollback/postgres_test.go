//go:build integration

package rollback

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/deploy-check/compare"
	"github.com/ai-workkit/deploy-check/demo/pgstore"
	"github.com/ai-workkit/deploy-check/internal/pgtest"
	"github.com/ai-workkit/deploy-check/run"
)

const template = "rollback_template"

// TestPostgresReleases는 답을 아는 데모 버전들로 결함은 잡고 정상 변경과 같은 버전은 통과시키는지 본다.
func TestPostgresReleases(t *testing.T) {
	ctx := t.Context()
	demo := filepath.Join(t.TempDir(), "demo")
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", demo, "../cmd/demo").CombinedOutput(); err != nil {
		t.Fatalf("build demo: %v\n%s", err, out)
	}
	server, err := pgtest.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
	})
	prepareTemplate(t, server)
	requests, err := compare.LoadRequests("testdata/requests/demo.yaml")
	if err != nil {
		t.Fatal(err)
	}
	command := func(version string, r pgstore.Release) []string {
		return []string{demo, "--addr", "127.0.0.1:0", "--version", version, "--release", r.Name}
	}
	check := func(t *testing.T, r pgstore.Release, version string) Report {
		t.Helper()
		var paths []string
		path := filepath.Join("../demo/pgstore/releases", r.Name+".sql")
		if _, err := os.Stat(path); err == nil {
			paths = append(paths, path)
		}
		migrations, err := LoadMigrations(paths)
		if err != nil {
			t.Fatal(err)
		}
		report, err := Run(ctx, Config{
			OldVersion: "v1", TargetVersion: version, Old: command("v1", pgstore.Base), New: command(version, r),
			Requests: requests, Migrations: migrations, Stores: []string{Postgres}, Repeat: 2, Timeout: 2 * time.Minute,
			AdminURL: server.AdminURL, RunURL: server.RunURL, Template: template,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(report.CleanupErrors) != 0 {
			t.Errorf("cleanup_errors = %q", report.CleanupErrors)
		}
		return report
	}

	for _, r := range pgstore.Releases() {
		version, want := "v2", run.Pass
		switch {
		case r.Name == pgstore.Base.Name:
			version = "v1"
		case r.Breaks:
			want = run.Fail
		}
		t.Run(r.Name, func(t *testing.T) {
			report := check(t, r, version)
			wantVerdict(t, report, want, "")
			if n := len(report.Checks); n != 8 {
				t.Errorf("checks = %d, want 8", n)
			}
		})
	}
	// 이전은 실행 계정으로 적용돼 다른 DB를 만들거나 지우지 못한다.
	t.Run("migration has no admin rights", func(t *testing.T) {
		err := migrate(ctx, server.RunURL, []Migration{{Path: "a.sql", sql: "CREATE DATABASE other"}})
		if err == nil || !strings.Contains(err.Error(), "42501") {
			t.Errorf("err = %v, want SQLSTATE 42501", err)
		}
	})
	// 거짓 실패는 드물게 날 수 있어 같은 버전끼리 여러 번 돌린다.
	t.Run("same version repeated", func(t *testing.T) {
		const runs = 10
		for i := range runs {
			if report := check(t, pgstore.Base, "v1"); report.Verdict != run.Pass {
				t.Errorf("%d번째: %s (%s) %s", i+1, report.Verdict, report.Reason, report.Detail)
			}
		}
	})
}

// prepareTemplate은 README의 템플릿을 만든다. 테이블 소유자가 실행 계정이다.
func prepareTemplate(t *testing.T, s *pgtest.Server) {
	t.Helper()
	ctx := context.Background()
	inside := strings.Replace(s.SuperURL, "/postgres?", "/"+template+"?", 1)
	for _, step := range []struct {
		url string
		sql []string
	}{
		{s.SuperURL, []string{"CREATE DATABASE " + template}},
		{inside, []string{"GRANT CREATE ON SCHEMA public TO dc_run", "SET ROLE dc_run", pgstore.Schema}},
		{s.SuperURL, []string{"ALTER DATABASE " + template + " WITH IS_TEMPLATE true ALLOW_CONNECTIONS false"}},
	} {
		if err := pgtest.Exec(ctx, step.url, step.sql...); err != nil {
			t.Fatal(err)
		}
	}
}
