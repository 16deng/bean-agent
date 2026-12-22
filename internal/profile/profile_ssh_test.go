package profile

import "testing"

func TestSSHTargetsResolutionAndValidation(t *testing.T) {
	if !ValidSSHTarget("dev@worker-01.example.com") {
		t.Fatal("valid user@host rejected")
	}
	if !ValidSSHTarget("worker_alias") {
		t.Fatal("valid alias rejected")
	}
	for _, bad := range []string{"", "-oProxyCommand=sh", "user@host extra", "user@host;rm", "host\nnext", "host\x00"} {
		if ValidSSHTarget(bad) {
			t.Fatalf("invalid ssh target %q accepted", bad)
		}
	}

	p := Profile{SSHTargets: map[string]string{"dev-a": "alice@hosta", "default": "bob@fallback"}}
	if host, ok := p.SSHTargetFor("dev-a"); !ok || host != "alice@hosta" {
		t.Fatalf("exact target = %q ok=%v", host, ok)
	}
	if host, ok := p.SSHTargetFor("dev-b"); !ok || host != "bob@fallback" {
		t.Fatalf("default target = %q ok=%v", host, ok)
	}
	empty := Profile{}
	if _, ok := empty.SSHTargetFor("dev-a"); ok {
		t.Fatal("empty targets resolved a host")
	}
	bad := Profile{SSHTargets: map[string]string{"dev-a": "-oProxyCommand=sh", "default": "okhost"}}
	if host, ok := bad.SSHTargetFor("dev-a"); !ok || host != "okhost" {
		t.Fatalf("invalid exact entry should fall back to default, got %q ok=%v", host, ok)
	}
}
