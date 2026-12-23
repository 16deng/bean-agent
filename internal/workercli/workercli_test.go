package workercli

import (
	"reflect"
	"testing"
)

func onceArgsFixture() []string {
	return []string{
		"--url", "http://127.0.0.1:8389", "--state", "/tmp/state", "--repo", "/repo",
		"--project", "fixture-project", "--harness", "command", "--role", "developer",
		"--run", "run_fixture", "--attempt", "2", "--completion-key", "finish",
		"--", "/bin/echo", "hello",
	}
}

func TestParseOnceArgsAndWarmPoolFlag(t *testing.T) {
	base := onceArgsFixture()
	got, err := parseOnceArgs(base, false, OnceUsage)
	if err != nil || got.warmPool || got.pty || got.attempt != 2 || got.completionKey != "finish" ||
		!reflect.DeepEqual(got.command, []string{"/bin/echo", "hello"}) {
		t.Fatalf("default parse = %+v err=%v", got, err)
	}
	warm := append(append([]string(nil), base[:18]...), append([]string{"--warm-pool=1"}, base[18:]...)...)
	got, err = parseOnceArgs(warm, true, PTYOnceUsage)
	if err != nil || !got.warmPool || !got.pty || !reflect.DeepEqual(got.command, []string{"/bin/echo", "hello"}) {
		t.Fatalf("warm pty parse = %+v err=%v", got, err)
	}

	bad := append([]string(nil), base...)
	bad[18] = "--warm-pool=0"
	if _, err := parseOnceArgs(bad, false, OnceUsage); err == nil {
		t.Fatal("unsupported warm-pool value accepted")
	}
	bad = append([]string(nil), base...)
	bad[15] = "02"
	if _, err := parseOnceArgs(bad, false, OnceUsage); err == nil {
		t.Fatal("non-canonical attempt accepted")
	}
	bad = append(append([]string(nil), base[:18]...), "--warm-pool=1", "--")
	if _, err := parseOnceArgs(bad, false, OnceUsage); err == nil {
		t.Fatal("missing command accepted")
	}
}
