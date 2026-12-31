// Package pgstore는 데모 서비스의 주문을 Postgres에 저장한다.
package pgstore

import (
	"context"
	_ "embed"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ai-workkit/deploy-check/demo"
)

// Schema는 템플릿 DB에 적용하는 SQL이다.
//
//go:embed schema.sql
var Schema string

// Store는 demo.OrderStore다.
type Store struct {
	pool    *pgxpool.Pool
	release Release
}

var _ demo.OrderStore = (*Store)(nil)

// Open은 Base의 저장소를 연다.
func Open(ctx context.Context, url string) (*Store, error) { return OpenRelease(ctx, url, Base) }

// OpenRelease는 접속해 본 뒤 r의 SQL을 쓰는 저장소를 돌려준다.
func OpenRelease(ctx context.Context, url string, r Release) (*Store, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	// pool은 첫 질의까지 접속하지 않는다.
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("database: %w", err)
	}
	return &Store{pool, r}, nil
}

// Close는 접속을 모두 닫는다.
func (s *Store) Close() { s.pool.Close() }

// Add는 주문 하나를 저장한다.
func (s *Store) Add(ctx context.Context, o demo.Order) error {
	_, err := s.pool.Exec(ctx, s.release.insert, o.ItemID, o.Quantity)
	return err
}

// List는 주문을 넣은 순서로 돌려준다. 모르는 상태의 주문이 있으면 오류다.
func (s *Store) List(ctx context.Context) ([]demo.Order, error) {
	rows, err := s.pool.Query(ctx, s.release.list)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (o demo.Order, err error) {
		var status string
		if err := row.Scan(&o.ItemID, &o.Quantity, &status); err != nil {
			return o, err
		}
		if !slices.Contains(s.release.statuses, status) {
			return o, fmt.Errorf("unknown order status %q", status)
		}
		return o, nil
	})
}
