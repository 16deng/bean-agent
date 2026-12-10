package domain

import "testing"

func TestScopeAndDigest(t *testing.T) {
	s := Spec{Path: Report, Operation: FirstLine, Title: "三月账本导出", Acceptor: "main"}
	if e := s.Validate(); e != nil {
		t.Fatal(e)
	}
	for _, mut := range []func(*Spec){
		func(x *Spec) { x.Path = "notes.md" }, func(x *Spec) { x.Operation = "replace_all" },
		func(x *Spec) { x.Title = "x\n# second" }, func(x *Spec) { x.Acceptor = "worker" },
	} {
		v := s
		mut(&v)
		if v.Validate() != Invalid || v.Digest() == s.Digest() {
			t.Fatalf("accepted modified scope: %#v", v)
		}
	}
	v := s
	v.Acceptor = "owner"
	if v.Validate() != nil || v.Digest() == s.Digest() {
		t.Fatal("acceptor must be bound to digest")
	}
}
