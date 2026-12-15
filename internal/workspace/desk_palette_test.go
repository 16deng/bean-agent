package workspace

import (
	"bufio"
	"strings"
	"testing"
)

func TestParseSGRMouseAndMalformedSequences(t *testing.T) {
	ev, ok := parseSGRMouse("0;15;2", false)
	if !ok || ev.button != 0 || ev.col != 15 || ev.row != 2 || ev.release {
		t.Fatalf("unexpected left press parse: %+v ok=%v", ev, ok)
	}
	ev, ok = parseSGRMouse("0;15;2", true)
	if !ok || !ev.release {
		t.Fatalf("unexpected left release parse: %+v ok=%v", ev, ok)
	}
	ev, ok = parseSGRMouse("64;40;12", false)
	if !ok || ev.button != 64 || ev.col != 40 || ev.row != 12 {
		t.Fatalf("unexpected wheel up parse: %+v ok=%v", ev, ok)
	}
	ev, ok = parseSGRMouse("65;40;12", false)
	if !ok || ev.button != 65 {
		t.Fatalf("unexpected wheel down parse: %+v ok=%v", ev, ok)
	}
	for _, bad := range []string{"", "0;1", "0;1;2;3", "0;0;1", "0;1;0", "-1;2;3", "0;a;2", "0;;2"} {
		if _, ok := parseSGRMouse(bad, false); ok {
			t.Fatalf("expected malformed SGR body %q to be rejected", bad)
		}
	}

	// Verify readDeskKey parses valid SGR mouse and safely drops malformed sequences without leaking chars.
	in := bufio.NewReader(strings.NewReader("\x1b[<0;12;2M\x1b[<0;;2Mx"))
	k1, err := readDeskKey(in, -1)
	if err != nil || k1.value != deskMouse || k1.mouse.col != 12 || k1.mouse.row != 2 {
		t.Fatalf("expected valid SGR mouse key, got %+v err=%v", k1, err)
	}
	k2, err := readDeskKey(in, -1)
	if err != nil || k2.value != 0 {
		t.Fatalf("expected malformed SGR sequence to be dropped, got %+v err=%v", k2, err)
	}
	k3, err := readDeskKey(in, -1)
	if err != nil || k3.value != 'x' {
		t.Fatalf("expected following rune 'x', got %+v err=%v", k3, err)
	}
}

func TestDeskTabHitAndSidebarHit(t *testing.T) {
	a := deskAppearance{pending: 2}
	// Wide tabs: "[Discussion]  Issues  Agents  Inbox (2)  Knowledge  Terminal"
	// Check hitting Issues (col ~15) and Inbox (col ~31).
	if p, ok := deskTabHit(a, 0, 80, 2); !ok || p != 0 {
		t.Fatalf("expected Discussion tab at col 2, got %d ok=%v", p, ok)
	}
	if p, ok := deskTabHit(a, 0, 80, 16); !ok || p != 1 {
		t.Fatalf("expected Issues tab at col 16, got %d ok=%v", p, ok)
	}
	if p, ok := deskTabHit(a, 0, 80, 32); !ok || p != inboxPage {
		t.Fatalf("expected Inbox tab at col 32, got %d ok=%v", p, ok)
	}
	if _, ok := deskTabHit(a, 0, 80, 79); ok {
		t.Fatal("expected miss past last tab")
	}

	issues := []Issue{
		{Number: 1, Plan: Plan{Proposal: Proposal{Goal: "First"}}},
		{Number: 2, Plan: Plan{Proposal: Proposal{Goal: "Second"}}},
	}
	// Sidebar rows: 1=Conversations, 2=Main, 3=#2, 4=#1, 5=Inbox, 6=Ctrl+P Menu
	if p, iss, menu, ok := deskSidebarHit(issues, nil, 24, 2); !ok || p != 0 || iss != 0 || menu {
		t.Fatalf("row 2 should hit Main: p=%d iss=%d menu=%v ok=%v", p, iss, menu, ok)
	}
	if p, iss, menu, ok := deskSidebarHit(issues, nil, 24, 3); !ok || p != 1 || iss != 2 || menu {
		t.Fatalf("row 3 should hit issue #2: p=%d iss=%d menu=%v ok=%v", p, iss, menu, ok)
	}
	if p, iss, menu, ok := deskSidebarHit(issues, nil, 24, 5); !ok || p != inboxPage || iss != 0 || menu {
		t.Fatalf("row 5 should hit Inbox: p=%d iss=%d menu=%v ok=%v", p, iss, menu, ok)
	}
	if _, _, menu, ok := deskSidebarHit(issues, nil, 24, 6); !ok || !menu {
		t.Fatalf("row 6 should hit Ctrl+P Menu: menu=%v ok=%v", menu, ok)
	}
}

func TestDeskMenuEntriesFilterAndModelCatalog(t *testing.T) {
	st := State{
		Config: Config{
			Main: "codex",
			Agents: map[string]Agent{
				"codex":   {Kind: "codex", Model: "gpt-5"},
				"builder": {Kind: "command", Command: "/bin/true", ModelFlag: "--model"},
			},
		},
	}
	entries := buildDeskMenuEntries(st, true, false, true)
	if len(entries) < 12 {
		t.Fatalf("expected full palette entries, got %d", len(entries))
	}
	filtered := filterDeskMenuEntries(entries, "use main: builder")
	if len(filtered) != 1 || filtered[0].kind != menuSwitchMain || filtered[0].agent != "builder" {
		t.Fatalf("unexpected main filter result: %+v", filtered)
	}
	mouseFiltered := filterDeskMenuEntries(entries, "mouse")
	if len(mouseFiltered) != 1 || mouseFiltered[0].kind != menuToggleMouse {
		t.Fatalf("unexpected mouse filter result: %+v", mouseFiltered)
	}
	models := parseModelCatalog("gpt-5.4  default\nclaude-sonnet-4\ngpt-5.4\n:\n,\n  \ninvalid model with\x00ctrl\n")
	if len(models) != 2 || models[0] != "gpt-5.4" || models[1] != "claude-sonnet-4" {
		t.Fatalf("unexpected parsed model catalog: %#v", models)
	}

	// Verify scrolled list click hits exact visible row and rejects header/footer clicks.
	// height=10 -> size=5, total=10, selected=7 -> start=3 (visible indices 3..7 on rows 4..8).
	if _, ok := deskListClickIndex(3, 7, 10, 10, 0); ok {
		t.Fatal("row 3 (heading) must not hit list item")
	}
	if idx, ok := deskListClickIndex(4, 7, 10, 10, 0); !ok || idx != 3 {
		t.Fatalf("row 4 should hit scrolled index 3, got %d ok=%v", idx, ok)
	}
	if idx, ok := deskListClickIndex(8, 7, 10, 10, 0); !ok || idx != 7 {
		t.Fatalf("row 8 should hit scrolled index 7, got %d ok=%v", idx, ok)
	}
	if _, ok := deskListClickIndex(9, 7, 10, 10, 0); ok {
		t.Fatal("row 9 (footer/notice outside viewport size) must not hit hidden item 8")
	}
}
