package pgstore

import (
	"fmt"
	"slices"
	"strings"
)

// Release는 되돌리기 확인의 답을 아는 버전 하나다. releases/<Name>.sql이 있으면 그 버전의 DB 이전이다.
type Release struct {
	Name         string
	Breaks       bool // 이 버전이 쓴 뒤 Base로 되돌리면 깨짐
	insert, list string
	statuses     []string // 읽을 수 있는 주문 상태
}

const (
	baseInsert = "INSERT INTO orders (item_id, quantity) VALUES ($1, $2)"
	baseList   = "SELECT item_id, quantity, status FROM orders ORDER BY id"
)

// Base는 schema.sql을 쓰는 버전이다.
var Base = Release{Name: "base", insert: baseInsert, list: baseList, statuses: []string{"placed"}}

// Releases는 Base와 그다음 버전들이다. 앞의 넷은 결함, 뒤의 넷은 정상 변경이다.
func Releases() []Release {
	placed := Base.statuses
	return []Release{
		Base,
		{"new-status", true, "INSERT INTO orders (item_id, quantity, status) VALUES ($1, $2, 'gift')", baseList, []string{"placed", "gift"}},
		{"rename-column", true, "INSERT INTO orders (item_id, amount) VALUES ($1, $2)", "SELECT item_id, amount, status FROM orders ORDER BY id", placed},
		{
			"unreadable-value", true, "INSERT INTO orders (item_id, quantity_text) VALUES ($1, $2::bigint::text)",
			"SELECT item_id, COALESCE(quantity, quantity_text::bigint), status FROM orders ORDER BY id", placed,
		},
		{
			"changed-unit", true, "INSERT INTO orders (item_id, quantity) VALUES ($1, $2::bigint * 100)",
			"SELECT item_id, quantity / 100, status FROM orders ORDER BY id", placed,
		},
		{"add-column", false, "INSERT INTO orders (item_id, quantity, channel) VALUES ($1, $2, 'app')", baseList, placed},
		{
			"expand-column", false, "INSERT INTO orders (item_id, quantity, amount) VALUES ($1, $2, $2)",
			"SELECT item_id, COALESCE(amount, quantity), status FROM orders ORDER BY id", placed,
		},
		{"add-index", false, baseInsert, baseList, placed},
		{
			"add-table", false, "WITH n AS (INSERT INTO order_notes (item_id, note) VALUES ($1, 'new')) " + baseInsert,
			baseList, placed,
		},
	}
}

// FindRelease는 이름으로 버전을 찾는다.
func FindRelease(name string) (Release, error) {
	releases := Releases()
	names := make([]string, len(releases))
	for i, r := range releases {
		names[i] = r.Name
	}
	if i := slices.Index(names, name); i >= 0 {
		return releases[i], nil
	}
	return Release{}, fmt.Errorf("unknown release %q (available: %s)", name, strings.Join(names, ", "))
}
