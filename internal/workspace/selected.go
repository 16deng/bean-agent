package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
)

func selectedFiles(ctx context.Context, tree *workspaceTree, base string, t Ticket) (map[string]string, error) {
	inputs := append(append([]string(nil), t.Read...), t.Write...)
	optional := stringsSet(t.Write)
	for _, path := range append(append([]string(nil), t.Read...), t.Knowledge...) {
		delete(optional, path)
	}
	result := make(map[string]string)
	total := 0
	for _, file := range inputs {
		if _, loaded := result[file]; loaded {
			continue
		}
		if _, err := tree.editable(file); err != nil {
			if optional[file] && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("selected file %s: %w", file, err)
		}
		b, err := tree.readText(file)
		if err != nil {
			return nil, fmt.Errorf("selected file %s: %w", file, err)
		}
		total += len(b)
		if total > maxMaterial {
			return nil, fmt.Errorf("selected file %s exceeds the text input limits", file)
		}
		result[file] = string(b)
	}
	for _, file := range t.Knowledge {
		content, err := committed(ctx, tree.repo, base, file)
		if err != nil {
			return nil, err
		}
		total += len(content)
		if total > maxMaterial {
			return nil, errors.New("selected knowledge exceeds the input budget")
		}
		result[file] = content
	}
	return result, nil
}
