package main

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestWorkerOnceRejectsInvalidSelectors(t *testing.T) {
	args := strings.Fields("--url http://127.0.0.1:8181 --state state --repo repo --project one --harness command --role dev --run run_" + domain.Hash(nil) + " --attempt 1 --completion-key finish -- /bin/true")
	for i, value := range map[int]string{3: "", 7: "../project", 9: "other", 11: "bad role", 13: "run_x", 15: "0", 17: "bad/key", 18: "-", 19: "relative"} {
		bad := slices.Clone(args)
		bad[i] = value
		var out bytes.Buffer
		err := runWorkerOnce(t.Context(), bad, &out)
		if err == nil || (!errors.Is(err, domain.Invalid) && err.Error() != workerOnceUsage) || out.Len() != 0 {
			t.Fatalf("argument %d: %v", i, err)
		}
	}
}
