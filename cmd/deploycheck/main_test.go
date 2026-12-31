package main

import (
	"bytes"
	"context"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestDispatchUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"nope"}, {"--suite", "x"}} {
		var stdout, stderr bytes.Buffer
		if code := dispatch(context.Background(), args, &stdout, &stderr); code != exitUsage {
			t.Errorf("%q: code = %d", args, code)
		}
		if !strings.Contains(stderr.String(), "usage:") || stdout.Len() != 0 {
			t.Errorf("%q: stdout = %q, stderr = %q", args, &stdout, &stderr)
		}
	}
}

// README에 적은 하위 명령은 모두 usage에 있어야 한다.
func TestReadmeCommandsExist(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile("`deploycheck ([a-z][a-z/-]*)").FindAllStringSubmatch(string(readme), -1)
	if len(found) == 0 {
		t.Fatal("no commands in README.md")
	}
	for _, m := range found {
		for name := range strings.SplitSeq(m[1], "/") {
			if !strings.Contains(usage, "deploycheck "+name+" ") {
				t.Errorf("README.md: %q: no such command %q", m[0], name)
			}
		}
	}
}
