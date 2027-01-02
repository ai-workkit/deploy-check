package compare

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/ai-workkit/deploy-check/run"
)

// redirect는 본문 없이 리다이렉트한다. location의 {self}는 받은 요청의 주소로 바꾼다.
func redirect(location string, more ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if location != "" {
			w.Header().Set("Location", strings.ReplaceAll(location, "{self}", "http://"+r.Host))
		}
		for i := 0; i+1 < len(more); i += 2 {
			w.Header().Add(more[i], more[i+1])
		}
		w.WriteHeader(http.StatusFound)
	}
}

func headerRun(t *testing.T, names []string, old, candidate http.HandlerFunc) Report {
	t.Helper()
	c := config(serve(t, old), serve(t, old), serve(t, candidate))
	for i := range c.Requests.Items {
		c.Requests.Items[i].CompareHeaders = names
	}
	return compareRun(t, c)
}

// 상태 코드와 본문이 같으면 헤더를 적지 않은 비교는 주소가 바뀐 리다이렉트를 통과시킨다.
func TestCompareHeadersOffByDefault(t *testing.T) {
	wantVerdict(t, headerRun(t, nil, redirect("/login"), redirect("/signin")), run.Pass, "")
}

func TestCompareHeadersFindsDifference(t *testing.T) {
	r := headerRun(t, []string{"Location"}, redirect("/login"), redirect("/signin"))
	wantVerdict(t, r, run.Fail, "")
	want := []Difference{{
		Field: "header:Location", Part: partValue, Seen: 3, Primary: "/login", Secondary: "/login", Candidate: "/signin",
	}}
	if got := only(t, r).Differences; !slices.Equal(got, want) {
		t.Fatalf("differences = %+v", got)
	}
}

func TestCompareHeadersFindsMissing(t *testing.T) {
	r := headerRun(t, []string{"Cache-Control"}, redirect("/a", "Cache-Control", "no-store"), redirect("/a"))
	wantVerdict(t, r, run.Fail, "")
	if d := only(t, r).Differences; len(d) != 2 || d[0].Part != partType || d[0].Candidate != "absent" {
		t.Fatalf("differences = %+v", d)
	}
}

// 세 대상은 포트가 달라, 자기 주소를 그대로 비교하면 늘 잡음이 되어 바뀐 경로를 가린다.
func TestCompareHeadersOwnAddress(t *testing.T) {
	names := []string{"Location"}
	wantVerdict(t, headerRun(t, names, redirect("{self}/login"), redirect("{self}/login")), run.Pass, "")
	wantVerdict(t, headerRun(t, names, redirect("{self}/login"), redirect("{self}/signin")), run.Fail, "")
	wantVerdict(t, headerRun(t, names, redirect("{self}/login"), redirect("https://example.test/login")), run.Fail, "")
}

func TestHeaderValue(t *testing.T) {
	const target = "http://127.0.0.1:80"
	for _, c := range []struct {
		name, value, want string
	}{
		{"Location", target + "/a?b=c", "/a?b=c"},
		{"Location", target, "/"},
		{"Location", target + "?b", "/?b"},
		{"Location", "http://127.0.0.1:8080/a", "http://127.0.0.1:8080/a"}, // 앞부분만 같은 다른 포트
		{"Content-Location", target + "/a", "/a"},
		{"Link", target + "/a", target + "/a"},
	} {
		if got := headerValue(c.name, []string{c.value}, target); got != c.want {
			t.Errorf("%s: %s = %q, want %q", c.name, c.value, got, c.want)
		}
	}
	if got := headerValue("Vary", []string{"Accept", "Origin"}, target); got != "Accept, Origin" {
		t.Errorf("여러 줄 = %q", got)
	}
}

// 응답마다 다른 헤더는 잡음이지만 사라진 것은 찾는다.
func TestCompareHeadersNoise(t *testing.T) {
	n := 0
	id := func(w http.ResponseWriter, _ *http.Request) {
		n++
		w.Header().Set("X-Request-Id", strings.Repeat("a", n))
	}
	r := headerRun(t, []string{"X-Request-Id"}, id, id)
	wantVerdict(t, r, run.Pass, "")
	if got := only(t, r).Noise; !slices.Equal(got, []string{"header:X-Request-Id value"}) {
		t.Fatalf("noise = %v", got)
	}
	wantVerdict(t, headerRun(t, []string{"X-Request-Id"}, id, func(http.ResponseWriter, *http.Request) {}), run.Fail, "")
}

func TestCompareHeadersUnseen(t *testing.T) {
	r := headerRun(t, []string{"Cahce-Control", "Location"}, redirect("/a"), redirect("/a"))
	if !slices.Equal(r.HeadersUnseen, []string{"Cahce-Control"}) {
		t.Fatalf("headers_unseen = %v", r.HeadersUnseen)
	}
}

func TestLoadRequestsCompareHeaders(t *testing.T) {
	file := func(names string) string {
		return "compare_headers: " + names + "\n" + head + "  - {name: a, method: GET, path: /a}\n"
	}
	r, err := load(t, file("[location, Cache-Control]"))
	if err != nil || !slices.Equal(r.Items[0].CompareHeaders, []string{"Location", "Cache-Control"}) {
		t.Fatalf("requests = %+v, err = %v", r, err)
	}
	for name, c := range map[string]struct{ names, want string }{
		"secret":       {"[Set-Cookie]", "Set-Cookie"},
		"content_type": {"[content-type]", "Content-Type"},
		"duplicate":    {"[Vary, vary]", "Vary"},
		"bad_name":     {`["a b"]`, "이름 규칙"},
		"empty":        {`[""]`, "이름 규칙"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := load(t, file(c.names)); !errors.Is(err, run.ErrInput) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}
