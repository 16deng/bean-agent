package live

import (
	"bytes"
	"context"

	"github.com/16deng/bean-agent/internal/domain"
)

type ResumeReport struct {
	Worker   Native          `json:"worker"`
	Delivery domain.Delivery `json:"delivery"`
	Events   []Event         `json:"events"`
}

type reservation struct {
	attempt, inputHash, published string
	spec                          domain.Spec
}

// Resume starts only the explicitly reserved replacement. It never dispatches
// a Run or signs a delivery.
func Resume(ctx context.Context, o Options, run int, attempt string) (r ResumeReport, err error) {
	if run < 1 || !domain.ValidRequestKey(attempt) {
		return r, domain.Invalid
	}
	v, err := o.Main.InspectRun(ctx, run)
	if err != nil {
		return r, err
	}
	if v.Attempt != attempt {
		return r, domain.WrongAttempt
	}
	if v.RunState != "retry_ready" || v.IssueState != "open" || len(v.RetryChecks) == 0 ||
		v.RetryChecks[len(v.RetryChecks)-1].Next != attempt {
		return r, domain.WrongState
	}
	if v.Spec != domain.CodingSpec("main") && v.Spec != domain.CodingSpec("owner") {
		return r, domain.Denied
	}
	j := &journal{}
	grant := reservation{attempt: attempt, inputHash: v.InputHash, spec: v.Spec}
	release := make(chan struct{})
	close(release)
	r.Worker, err = execute(ctx, o, run, &grant, j, make(chan struct{}), release)
	r.Events = j.snapshot()
	if err != nil {
		return r, err
	}
	current, err := o.Main.InspectRun(ctx, run)
	if err != nil {
		return r, err
	}
	if current.Attempt != attempt || current.InputHash != v.InputHash ||
		current.Spec != v.Spec || current.RunState != "succeeded" || !domain.ValidDigest(grant.published) || current.OutputHash != grant.published ||
		current.ActualPath != domain.CodingFile(run) || current.WriteState != "written" ||
		current.Tests == nil || current.Tests.Suite != v.Spec.Suite || current.Tests.Before.Exit != 1 || current.Tests.After.Exit != 0 ||
		len(current.File) == 0 || !bytes.Equal(current.File, current.Candidate) || domain.Hash(current.File) != current.OutputHash {
		return r, domain.BadArtifact
	}
	r.Delivery = current.Delivery
	return r, nil
}
