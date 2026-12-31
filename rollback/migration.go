package rollback

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"regexp"

	"github.com/jackc/pgx/v5"

	"github.com/ai-workkit/deploy-check/isolate"
	"github.com/ai-workkit/deploy-check/run"
	"github.com/ai-workkit/deploy-check/rundb"
)

// downMark는 한 파일에 되돌리는 SQL을 함께 적는 도구(goose, sql-migrate, dbmate)의 표시다.
// 파일을 통째로 실행하면 이전이 취소돼 아무것도 바뀌지 않은 DB를 확인하게 된다.
var downMark = regexp.MustCompile(`(?im)^[ \t]*--[ \t]*(\+goose|\+migrate|migrate:)[ \t]*down\b`)

// Migration은 새 버전의 DB 이전 파일 하나다.
type Migration struct {
	Path   string `json:"path"`
	Digest string `json:"digest"` // "sha256:<hex>"
	sql    string
}

// LoadMigrations는 파일을 주어진 순서로 읽는다. 오류는 run.ErrInput으로 감싼다.
func LoadMigrations(paths []string) ([]Migration, error) {
	out := []Migration{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("%w: migration: %w", run.ErrInput, err)
		}
		if downMark.Match(data) {
			return nil, fmt.Errorf("%w: migration %q에 되돌리는 SQL이 함께 있음. 적용할 SQL만 따로 줘야 함", run.ErrInput, path)
		}
		out = append(out, Migration{path, fmt.Sprintf("sha256:%x", sha256.Sum256(data)), string(data)})
	}
	return out, nil
}

// migrate는 실행 계정으로 이전을 적용한다. 관리 계정은 다른 DB를 지울 수 있어 PR에서 온 SQL에 쓰지 않는다.
func migrate(ctx context.Context, url string, migrations []Migration) (err error) {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return &rundb.Error{Op: "DB 이전 접속 실패", Err: err}
	}
	closeCtx := context.WithoutCancel(ctx)
	defer func() {
		closeCtx, cancel := context.WithTimeout(closeCtx, isolate.StopGrace)
		defer cancel()
		if closeErr := conn.Close(closeCtx); closeErr != nil {
			err = errors.Join(err, &rundb.Error{Op: "DB 이전 접속 종료 실패", Err: closeErr})
		}
	}()
	for _, m := range migrations {
		if _, err := conn.Exec(ctx, m.sql); err != nil {
			return &rundb.Error{Op: fmt.Sprintf("DB 이전 적용 실패 %q", m.Path), Err: err}
		}
	}
	return nil
}
