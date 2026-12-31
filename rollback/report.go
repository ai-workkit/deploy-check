package rollback

import (
	"time"

	"github.com/ai-workkit/deploy-check/compare"
	"github.com/ai-workkit/deploy-check/run"
)

// Phase는 요청을 보낸 단계다.
type Phase string

const (
	Seed    Phase = "seed"    // 옛 버전만 떠 있고 이전하기 전
	Mixed   Phase = "mixed"   // 이전한 뒤 두 버전이 함께 떠 있음
	Restore Phase = "restore" // 새 버전을 끄고 옛 버전을 다시 띄움
)

// 두 버전이 함께 쓰는 저장소. 지금은 Postgres만 확인한다.
const (
	Postgres = "postgres"
	Cache    = "cache"
	Queue    = "queue"
)

// Report는 rollback.json의 내용이다.
type Report struct {
	SchemaVersion  int           `json:"schema_version"`
	Service        string        `json:"service"`
	OldVersion     string        `json:"old_version"`
	TargetVersion  string        `json:"target_version"`
	RequestsDigest string        `json:"requests_digest"`
	Migrations     []Migration   `json:"migrations"`
	Repeat         int           `json:"repeat"`
	StartedAt      time.Time     `json:"started_at"`
	FinishedAt     time.Time     `json:"finished_at"`
	Verdict        run.Verdict   `json:"verdict"`          // pass는 되돌려도 됨, fail은 되돌리면 깨짐
	Reason         run.Reason    `json:"reason,omitempty"` // Undecidable일 때만
	Detail         string        `json:"detail,omitempty"`
	Stores         []StoreResult `json:"stores"`
	Checks         []Check       `json:"checks"`
	CleanupErrors  []string      `json:"cleanup_errors,omitempty"` // 지우지 못한 DB
}

// StoreResult는 저장소 종류 하나의 판정이다. 서비스가 쓰지 않는다고 준 종류는 싣지 않는다.
type StoreResult struct {
	Name    string      `json:"name"`
	Verdict run.Verdict `json:"verdict"`
	Reason  run.Reason  `json:"reason,omitempty"`
}

// Check는 한 단계에서 한 버전이 요청 하나에 준 응답의 판정이다.
// 비교 대상은 같은 순서로 옛 버전만 쓴 대조 실행 둘(primary, secondary)의 응답이다.
type Check struct {
	Phase   Phase `json:"phase"`
	Version slot  `json:"version"` // old, new
	compare.RequestResult
}
