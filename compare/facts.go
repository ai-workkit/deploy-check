package compare

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

const (
	maxFacts    = 20_000
	headerField = "header:"
)

var errResponseLimit = errors.New("response limit")

// fact는 응답에서 읽은 사실 하나의 타입과 값이다.
type fact struct{ typ, value string }

var absent = fact{"absent", "absent"}

// facts의 키는 status, content-type, header:<이름>, body:<JSON Pointer>이고 본문이 JSON이 아니면 body 하나다.
type facts map[string]fact

var pointerEscape = strings.NewReplacer("~", "~0", "/", "~1")

// factsOf는 응답 하나를 사실의 집합으로 바꾼다. contentType과 body가 비어 있으면 그 사실이 없다.
func factsOf(status int, contentType string, body []byte) (facts, error) {
	f := facts{"status": {"number", strconv.Itoa(status)}}
	if contentType != "" {
		f["content-type"] = fact{"string", contentType}
	}
	switch {
	case len(body) == 0:
	case !json.Valid(body):
		f["body"] = fact{"string", fmt.Sprintf("sha256:%x", sha256.Sum256(body))}
	default:
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if err := f.add("body:", v); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// addHeaders는 응답에 있는 헤더만 넣는다. target은 요청을 보낸 주소다.
func (f facts) addHeaders(names []string, h http.Header, target string) {
	for _, name := range names {
		if values := h.Values(name); len(values) > 0 {
			f[headerField+name] = fact{"string", headerValue(name, values, target)}
		}
	}
}

// headerValue는 헤더 값을 한 줄로 합친다.
// 세 대상은 주소가 서로 달라, 자기를 가리키는 주소는 경로만 남겨야 잡음이 되지 않는다.
func headerValue(name string, values []string, target string) string {
	value := strings.Join(values, ", ")
	if name != "Location" && name != "Content-Location" {
		return value
	}
	switch path, own := strings.CutPrefix(value, target); {
	case !own:
		return value
	case strings.HasPrefix(path, "/"):
		return path
	case path == "" || path[0] == '?' || path[0] == '#':
		return "/" + path
	}
	return value
}

func (f facts) add(key string, v any) error {
	if len(f) >= maxFacts {
		return errResponseLimit
	}
	switch v := v.(type) {
	case map[string]any:
		f[key] = fact{typ: "object"}
		for name, child := range v {
			if err := f.add(key+"/"+pointerEscape.Replace(name), child); err != nil {
				return err
			}
		}
	case []any:
		f[key] = fact{"array", strconv.Itoa(len(v))}
		for i, child := range v {
			if err := f.add(key+"/"+strconv.Itoa(i), child); err != nil {
				return err
			}
		}
	case string:
		f[key] = fact{"string", v}
	case json.Number:
		f[key] = fact{"number", v.String()}
	case bool:
		f[key] = fact{"bool", strconv.FormatBool(v)}
	case nil:
		f[key] = fact{"null", "null"}
	}
	return nil
}

// get은 없는 사실을 absent로 돌려준다.
func (f facts) get(key string) fact {
	if v, ok := f[key]; ok {
		return v
	}
	return absent
}
