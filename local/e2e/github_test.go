package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
)

const (
	configRepo = "example-org/example-config"
	configPath = "apps/demo/prod/kustomization.yaml"
	linePrefix = "    digest: sha256:"
)

type commit struct{ parent, message, content string }

// github는 파일 하나가 든 설정 저장소의 가짜 GitHub다. 트리의 sha는 그 내용을 만든 커밋이나 요청의 해시다.
type github struct {
	token   string
	mu      sync.Mutex
	head    string
	commits map[string]commit
	trees   map[string]string // sha → 파일 내용
}

func newGitHub(token, digest string) *github {
	g := &github{token: token, commits: map[string]commit{}, trees: map[string]string{}}
	g.push("처음", "images:\n  - name: demo\n"+linePrefix+digest+"\n")
	return g
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:20])
}

// push는 사람이 올린 커밋이다.
func (g *github) push(message, content string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.head = g.add(commit{g.head, message, content})
}

func (g *github) add(c commit) string {
	id := sha("commit" + c.parent + c.message + c.content)
	g.commits[id] = c
	g.trees[id] = c.content
	return id
}

// history는 브랜치의 커밋을 새것부터 준다.
func (g *github) history() []string {
	var out []string
	for id := g.head; id != ""; id = g.commits[id].parent {
		out = append(out, id)
	}
	return out
}

func (g *github) state() (head string, commits int, tip commit) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.head, len(g.history()), g.commits[g.head]
}

// changed는 바뀐 줄의 수다. 줄 수가 같은 변경만 다룬다.
func changed(before, after string) int {
	a, b := strings.Split(before, "\n"), strings.Split(after, "\n")
	n := 0
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			n++
		}
	}
	return n
}

func (g *github) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	path, ok := strings.CutPrefix(r.URL.Path, "/repos/"+configRepo+"/")
	if !ok || r.Header.Get("Authorization") != "Bearer "+g.token {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	type object = map[string]any
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	var in struct {
		Message, SHA string
		BaseTree     string `json:"base_tree"`
		Tree         json.RawMessage
		Parents      []string
		Force        *bool
	}
	if r.Method != http.MethodGet {
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			reply(http.StatusBadRequest, object{"message": err.Error()})
			return
		}
	}
	listed := func(id string) object {
		c, parents := g.commits[id], []object{}
		if c.parent != "" {
			parents = append(parents, object{"sha": c.parent})
		}
		return object{"sha": id, "commit": object{"message": c.message}, "parents": parents, "tree": object{"sha": id}}
	}
	last := path[strings.LastIndex(path, "/")+1:]
	_, known := g.commits[last]
	switch {
	case r.Method == http.MethodGet && path == "git/ref/heads/main":
		reply(200, object{"ref": "refs/heads/main", "object": object{"type": "commit", "sha": g.head}})
	case r.Method == http.MethodGet && path == "git/trees/"+last && known:
		reply(200, object{"truncated": false, "tree": []object{{"path": configPath, "mode": "100644", "type": "blob"}}})
	case r.Method == http.MethodGet && path == "contents/"+configPath && g.trees[r.URL.Query().Get("ref")] != "":
		_, _ = w.Write([]byte(g.trees[r.URL.Query().Get("ref")]))
	case r.Method == http.MethodGet && path == "git/commits/"+last && known:
		reply(200, listed(last))
	case r.Method == http.MethodGet && path == "commits":
		out := []object{}
		for _, id := range g.history() {
			out = append(out, listed(id))
		}
		reply(200, out)
	case r.Method == http.MethodGet && path == "commits/"+last && known:
		out, c := listed(last), g.commits[last]
		n := changed(g.commits[c.parent].content, c.content)
		out["files"] = []object{{"filename": configPath, "additions": n, "deletions": n}}
		reply(200, out)
	case r.Method == http.MethodPost && path == "git/trees":
		var entries []struct{ Path, Content string }
		if err := json.Unmarshal(in.Tree, &entries); err != nil || len(entries) != 1 || entries[0].Path != configPath || g.trees[in.BaseTree] == "" {
			reply(422, object{"message": "tree"})
			return
		}
		id := sha("tree" + entries[0].Content)
		g.trees[id] = entries[0].Content
		reply(201, object{"sha": id})
	case r.Method == http.MethodPost && path == "git/commits":
		var tree string
		if err := json.Unmarshal(in.Tree, &tree); err != nil || g.trees[tree] == "" || len(in.Parents) != 1 {
			reply(422, object{"message": "commit"})
			return
		}
		reply(201, object{"sha": g.add(commit{in.Parents[0], in.Message, g.trees[tree]})})
	case r.Method == http.MethodPatch && path == "git/refs/heads/main":
		// 앞으로만 옮긴다.
		if c, ok := g.commits[in.SHA]; !ok || in.Force == nil || *in.Force || c.parent != g.head {
			reply(422, object{"message": "Update is not a fast forward"})
			return
		}
		g.head = in.SHA
		reply(200, object{"object": object{"sha": g.head}})
	default:
		reply(http.StatusNotFound, object{"message": fmt.Sprintf("%s %s", r.Method, path)})
	}
}

func TestGitHubRefusesNonFastForward(t *testing.T) {
	g := newGitHub("t", strings.Repeat("a", 64))
	base, _, tip := g.state()
	late := g.add(commit{base, "늦음", tip.content})
	g.push("먼저", tip.content+"\n")
	head, _, _ := g.state()
	r, err := http.NewRequest(http.MethodPatch, "/repos/"+configRepo+"/git/refs/heads/main", strings.NewReader(`{"sha":"`+late+`","force":false}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer t")
	w := &recorder{header: http.Header{}}
	g.ServeHTTP(w, r)
	if now, _, _ := g.state(); w.status != 422 || now != head {
		t.Errorf("상태 %d, head가 바뀜: %v", w.status, now != head)
	}
}

type recorder struct {
	header http.Header
	status int
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) WriteHeader(status int)      { r.status = status }
func (r *recorder) Write(b []byte) (int, error) { return len(b), nil }
