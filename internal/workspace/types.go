// Package workspace coordinates development in an explicitly selected Git project.
package workspace

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

const (
	maxFile     = 128 << 10
	maxMaterial = 768 << 10
	maxResponse = 2 << 20
)

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)

type Agent struct {
	Kind       string   `json:"kind"`
	Command    string   `json:"command,omitempty"`
	Model      string   `json:"model,omitempty"`
	Args       []string `json:"args,omitempty"`
	ModelFlag  string   `json:"model_flag,omitempty"`
	ModelsArgv []string `json:"models_argv,omitempty"`
}

type Check struct {
	Argv []string `json:"argv"`
}

type Config struct {
	Main        string           `json:"main"`
	Reviewer    string           `json:"reviewer"`
	Agents      map[string]Agent `json:"agents"`
	Checks      map[string]Check `json:"checks"`
	Context     []string         `json:"context,omitempty"`
	Knowledge   []string         `json:"knowledge,omitempty"`
	Toolchain   []string         `json:"read_only_toolchain,omitempty"`
	Sandbox     string           `json:"sandbox,omitempty"`
	Parallelism int              `json:"parallelism,omitempty"`
	Revisions   int              `json:"revisions,omitempty"`
}

type Ticket struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Brief     string   `json:"brief"`
	Agent     string   `json:"agent"`
	Read      []string `json:"read,omitempty"`
	Write     []string `json:"write"`
	Knowledge []string `json:"knowledge,omitempty"`
	Depends   []string `json:"depends,omitempty"`
	Checks    []string `json:"checks,omitempty"`
}

type Proposal struct {
	Goal    string   `json:"goal"`
	Tickets []Ticket `json:"tickets"`
}

type Plan struct {
	Proposal
	Base   string `json:"base_commit"`
	Config Config `json:"config"`
}

type Discussion struct {
	Role         string    `json:"role"`
	Text         string    `json:"text"`
	At           time.Time `json:"at"`
	Session      string    `json:"session,omitempty"`
	MessageID    string    `json:"message_id,omitempty"`
	ReplyPending bool      `json:"reply_pending,omitempty"`
	ContextScope string    `json:"context_scope,omitempty"`
}

type Comment struct {
	Ticket   string        `json:"ticket"`
	Text     string        `json:"text"`
	Mentions []string      `json:"mentions,omitempty"`
	At       time.Time     `json:"at"`
	Delivery *issueMessage `json:"delivery,omitempty"`
}

type TestResult struct {
	Name   string `json:"name"`
	Exit   int    `json:"exit"`
	Output string `json:"output"`
}

// Change describes one file operation. RenameFrom moves the existing file to Path.
// Otherwise, nil Content deletes the file and a pointer to "" writes an empty file.
type Change struct {
	Path       string  `json:"path"`
	Content    *string `json:"content"`
	RenameFrom string  `json:"rename_from,omitempty"`
}

func (c Change) MarshalJSON() ([]byte, error) {
	if c.RenameFrom != "" && c.Content == nil {
		return json.Marshal(struct {
			Path       string `json:"path"`
			RenameFrom string `json:"rename_from"`
		}{Path: c.Path, RenameFrom: c.RenameFrom})
	}
	// Keep content:null and the original field order for existing candidate digests.
	type fields Change
	return json.Marshal(fields(c))
}

func (c *Change) UnmarshalJSON(data []byte) error {
	var value struct {
		Path       string          `json:"path"`
		Content    json.RawMessage `json:"content"`
		RenameFrom json.RawMessage `json:"rename_from"`
	}
	if err := decode(data, &value); err != nil {
		return err
	}
	change := Change{Path: value.Path}
	if value.RenameFrom != nil {
		if value.Content != nil {
			return errors.New("rename cannot include content")
		}
		if json.Unmarshal(value.RenameFrom, &change.RenameFrom) != nil || change.RenameFrom == "" {
			return errors.New("rename_from must be a nonempty path")
		}
	} else {
		if value.Content == nil {
			return errors.New("change must explicitly supply content, null or rename_from")
		}
		if err := json.Unmarshal(value.Content, &change.Content); err != nil {
			return err
		}
	}
	*c = change
	return nil
}

type Candidate struct {
	Plan    string       `json:"plan"`
	Ticket  string       `json:"ticket"`
	Attempt int          `json:"attempt"`
	Changes []Change     `json:"changes"`
	Patch   []byte       `json:"patch"`
	Tests   []TestResult `json:"tests"`
	Session string       `json:"session,omitempty"`
}

type Review struct {
	Digest  string `json:"digest"`
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
	Session string `json:"session"`
}

type Attempt struct {
	Number    int       `json:"number"`
	Candidate string    `json:"candidate,omitempty"`
	Worker    string    `json:"worker_session,omitempty"`
	Review    *Review   `json:"review,omitempty"`
	Notes     string    `json:"notes,omitempty"`
	Started   time.Time `json:"started_at,omitzero"`
	Received  time.Time `json:"received_at,omitzero"`
}

type Run struct {
	Status    string     `json:"status"`
	Reason    string     `json:"reason,omitempty"`
	Attempts  []Attempt  `json:"attempts,omitempty"`
	IssueTurn *issueTurn `json:"issue_turn,omitempty"`
}

type Issue struct {
	Number         int            `json:"number"`
	Digest         string         `json:"digest"`
	Plan           Plan           `json:"plan"`
	Planner        string         `json:"planner_session,omitempty"`
	Approved       bool           `json:"approved"`
	Runs           map[string]Run `json:"runs"`
	Comments       []Comment      `json:"comments,omitempty"`
	Final          string         `json:"final,omitempty"`
	Phase          string         `json:"phase"`
	Reason         string         `json:"reason,omitempty"`
	Summary        string         `json:"summary,omitempty"`
	SummarySession string         `json:"summary_session,omitempty"`
	Accepted       bool           `json:"accepted"`
}

type State struct {
	Version            int          `json:"version"`
	Repository         string       `json:"repository"`
	ProjectID          string       `json:"project_id,omitempty"`
	Config             Config       `json:"config"`
	Discussion         []Discussion `json:"discussion,omitempty"`
	Issues             []Issue      `json:"issues,omitempty"`
	DiscussionCommands []string     `json:"discussion_commands,omitempty"`
}

func digest(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err) // Callers pass only types defined by this package.
	}
	return domain.Hash(data)
}

func decode(data []byte, dest any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("expected exactly one JSON value")
	}
	return nil
}

func validPath(s string) bool {
	if !fs.ValidPath(s) || s == "." || s != path.Clean(s) || len(s) > 240 ||
		strings.ContainsAny(s, "\\:\x00\r\n\t") {
		return false
	}
	for _, part := range strings.Split(s, "/") {
		if part == ".." || strings.EqualFold(part, ".git") {
			return false
		}
	}
	return true
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func stringsSet(values []string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}
	return set
}

func (c *Config) validate() error {
	if c.Parallelism == 0 {
		c.Parallelism = 2
	}
	if c.Revisions == 0 {
		c.Revisions = 2
	}
	if c.Parallelism < 1 || c.Parallelism > 8 || c.Revisions < 1 || c.Revisions > 5 {
		return errors.New("parallelism must be 1–8 and revisions must be 1–5")
	}
	if _, ok := c.Agents[c.Main]; !ok {
		return errors.New("configure the main Agent")
	}
	if _, ok := c.Agents[c.Reviewer]; !ok {
		return errors.New("configure the review Agent")
	}
	for name, agent := range c.Agents {
		if err := agent.validate(name); err != nil {
			return err
		}
	}
	if len(c.Checks) == 0 {
		return errors.New("configure at least one project check")
	}
	for name, check := range c.Checks {
		if !namePattern.MatchString(name) || len(check.Argv) == 0 || strings.TrimSpace(check.Argv[0]) == "" {
			return fmt.Errorf("invalid check %q", name)
		}
	}
	for _, files := range [][]string{c.Context, c.Knowledge} {
		if len(files) > 24 {
			return errors.New("select at most 24 files per context list")
		}
		for _, file := range files {
			if !validPath(file) {
				return fmt.Errorf("invalid context path %q", file)
			}
		}
	}
	return nil
}

func (p Proposal) validate(c Config) error {
	if strings.TrimSpace(p.Goal) == "" || len(p.Goal) > 8192 || len(p.Tickets) < 1 || len(p.Tickets) > 24 {
		return errors.New("a plan needs a goal and 1–24 tasks")
	}
	notes := stringsSet(c.Knowledge)
	tickets := make(map[string]Ticket)
	writers := make(map[string]string)
	for _, task := range p.Tickets {
		if !namePattern.MatchString(task.ID) || task.ID == "integration" || tickets[task.ID].ID != "" ||
			strings.TrimSpace(task.Title) == "" || len(task.Title) > 160 ||
			strings.TrimSpace(task.Brief) == "" || len(task.Brief) > 8192 {
			return fmt.Errorf("invalid task %q", task.ID)
		}
		if _, ok := c.Agents[task.Agent]; !ok {
			return fmt.Errorf("%s: unknown Agent %q", task.ID, task.Agent)
		}
		if len(task.Write) == 0 || len(task.Write) > 24 || len(task.Read) > 48 ||
			len(task.Knowledge) > 24 || len(task.Depends) > 24 || len(task.Checks) > 24 {
			return fmt.Errorf("%s: invalid file, dependency or check count", task.ID)
		}
		for _, file := range append(append([]string(nil), task.Read...), task.Write...) {
			if !validPath(file) {
				return fmt.Errorf("%s: invalid path %q", task.ID, file)
			}
		}
		for _, file := range task.Write {
			if owner, used := writers[file]; used {
				return fmt.Errorf("%s: %s is already assigned to %s", task.ID, file, owner)
			}
			for other, owner := range writers {
				if strings.HasPrefix(file, other+"/") || strings.HasPrefix(other, file+"/") {
					return fmt.Errorf("%s: %s overlaps %s from %s", task.ID, file, other, owner)
				}
			}
			writers[file] = task.ID
		}
		for _, file := range task.Knowledge {
			if !notes[file] {
				return fmt.Errorf("%s: %s is not registered as project knowledge", task.ID, file)
			}
		}
		for _, check := range task.Checks {
			if _, ok := c.Checks[check]; !ok {
				return fmt.Errorf("%s: unknown check %q", task.ID, check)
			}
		}
		tickets[task.ID] = task
	}
	seen, visiting := make(map[string]bool), make(map[string]bool)
	var visit func(string) error
	visit = func(id string) error {
		task, exists := tickets[id]
		if !exists || visiting[id] {
			return fmt.Errorf("invalid or circular dependency %q", id)
		}
		if seen[id] {
			return nil
		}
		visiting[id] = true
		for _, dep := range task.Depends {
			if err := visit(dep); err != nil {
				return err
			}
		}
		delete(visiting, id)
		seen[id] = true
		return nil
	}
	for _, task := range p.Tickets {
		if err := visit(task.ID); err != nil {
			return err
		}
	}
	return nil
}

func allPassed(tests []TestResult) bool {
	if len(tests) == 0 {
		return false
	}
	for _, test := range tests {
		if test.Exit != 0 {
			return false
		}
	}
	return true
}
