package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

const projectModelProvider = "bean_project"

// ThreadState names the private Codex directory for one conversation scope.
// A nonempty ResumeID requests exactly that thread, with no start fallback.
type ThreadState struct {
	Dir      string
	ResumeID string
}

var ErrResumeThread = errors.New("could not restore the Codex thread")

const projectProviderConfig = `
[shell_environment_policy]
inherit = "none"

[model_providers.bean_project]
name = "BeanAgent project API"
base_url = "https://api.openai.com/v1"
env_key = "OPENAI_API_KEY"
wire_api = "responses"
requires_openai_auth = false
`

func writeNativeFile(dir, path string, data []byte) error {
	file, err := os.CreateTemp(dir, ".bean-native-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err = os.Rename(file.Name(), path); err != nil {
		return err
	}
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}

func (s *Session) openThread(ctx context.Context, o Options) error {
	params := map[string]any{
		"cwd": s.Dir, "permissions": "bean", "approvalPolicy": "never",
		"runtimeWorkspaceRoots": []string{s.Dir}, "baseInstructions": o.Instructions,
	}
	if o.Model != "" {
		params["model"] = o.Model
	}
	resume := o.Thread != nil && o.Thread.ResumeID != ""
	method := "thread/start"
	if resume {
		method = "thread/resume"
		params["threadId"] = o.Thread.ResumeID
		params["excludeTurns"] = true
	} else {
		params["dynamicTools"] = o.Tools
		params["ephemeral"] = o.Thread == nil
		params["environments"] = []any{}
		params["selectedCapabilityRoots"] = []any{}
	}
	if o.Thread != nil {
		params["modelProvider"] = projectModelProvider
		if !resume {
			params["allowProviderModelFallback"] = false
		}
	}
	result, err := s.call(ctx, method, params)
	if err != nil {
		if resume {
			return fmt.Errorf("%w: %w", ErrResumeThread, err)
		}
		return err
	}
	var got struct {
		Thread                  struct{ ID string }
		Model, ModelProvider    string
		Cwd, ApprovalPolicy     string
		ActivePermissionProfile struct{ ID string }
		RuntimeWorkspaceRoots   []string
	}
	switch {
	case json.Unmarshal(result, &got) != nil || strings.TrimSpace(got.Thread.ID) == "":
		err = errors.New("Codex did not return a real thread ID")
	case resume && got.Thread.ID != o.Thread.ResumeID:
		err = errors.New("Codex returned a different thread ID")
	case o.Thread != nil && (got.ModelProvider != projectModelProvider || got.Model == "" ||
		o.Model != "" && got.Model != o.Model || got.ApprovalPolicy != "never" || got.Cwd != s.Dir ||
		got.ActivePermissionProfile.ID != "bean" ||
		len(got.RuntimeWorkspaceRoots) != 0 && !slices.Equal(got.RuntimeWorkspaceRoots, []string{s.Dir})):
		err = errors.New("Codex did not confirm the project model and permissions")
	}
	if err != nil {
		if resume {
			return fmt.Errorf("%w: %w", ErrResumeThread, err)
		}
		return err
	}
	s.ID, s.Model = got.Thread.ID, got.Model
	return nil
}
