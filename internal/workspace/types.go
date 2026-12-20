package workspace

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"path"
	"regexp"
	"strings"
)

const (
	fileMode     = 0600
	maxFile      = 128 << 10
	maxMaterial  = 768 << 10
	maxResponse  = 2 << 20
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
	Reviewer    string           `json:"reviewer,omitempty"`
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

func stringsSet(values []string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}
	return set
}
