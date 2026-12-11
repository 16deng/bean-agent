package domain

import (
	"strings"
	"testing"
)

func TestValidProjectID(t *testing.T) {
	valid := []string{"a", "proj_0123456789abcdef", "my-project_1", strings.Repeat("a", 64)}
	for _, id := range valid {
		if !ValidProjectID(id) {
			t.Errorf("ValidProjectID(%q) = false, want true", id)
		}
	}
	invalid := []string{"", "-abc", "_abc", "Proj_1", "proj.1", "proj/1", "proj 1", strings.Repeat("a", 65)}
	for _, id := range invalid {
		if ValidProjectID(id) {
			t.Errorf("ValidProjectID(%q) = true, want false", id)
		}
	}
}

func TestProjectRegistrationValidate(t *testing.T) {
	commit40 := strings.Repeat("a", 40)
	commit64 := strings.Repeat("0123456789abcdef", 4)

	okCases := []ProjectRegistration{
		{Name: "local", GitRemote: "/repos/sprint#2/project.git", InitialCommit: commit40},
		{Name: "scp", GitRemote: "git@[2001:db8::1]:project.git", InitialCommit: commit40},
		{Name: "bean-agent", InitialCommit: commit40},
		{Name: "中文项目", GitRemote: "https://github.com/16deng/bean-agent.git", InitialCommit: commit64},
	}
	for _, reg := range okCases {
		if err := reg.Validate(); err != nil {
			t.Errorf("Validate(%+v) = %v, want nil", reg, err)
		}
	}

	badCases := []ProjectRegistration{
		{Name: "helper", GitRemote: "fixture::opaque", InitialCommit: commit40},
		{Name: "", InitialCommit: commit40},
		{Name: "   ", InitialCommit: commit40},
		{Name: "bad\nname", InitialCommit: commit40},
		{Name: strings.Repeat("x", 129), InitialCommit: commit40},
		{Name: "ok", GitRemote: " https://example.com/repo.git", InitialCommit: commit40},
		{Name: "ok", GitRemote: "https://example.com/\nrepo.git", InitialCommit: commit40},
		{Name: "ok", InitialCommit: ""},
		{Name: "ok", InitialCommit: strings.Repeat("A", 40)},
		{Name: "ok", InitialCommit: strings.Repeat("a", 39)},
		{Name: "ok", InitialCommit: strings.Repeat("g", 40)},
	}
	for _, reg := range badCases {
		if err := reg.Validate(); err != Invalid {
			t.Errorf("Validate(%+v) = %v, want %v", reg, err, Invalid)
		}
	}
}
