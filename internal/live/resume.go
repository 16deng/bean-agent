package live

import (
	"bytes"
	"context"
	"fmt"

	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
)

type ResumeReport struct {
	Worker          Native                         `json:"worker"`
	Delivery        domain.Delivery                `json:"delivery"`
	KnowledgeSource *domain.ProjectMarkdownReceipt `json:"knowledge_source,omitempty"`
	Events          []Event                        `json:"events"`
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
	if v.KnowledgeSource == nil {
		if v.Spec != domain.CodingSpec("main") && v.Spec != domain.CodingSpec("owner") {
			return r, domain.Denied
		}
	} else {
		if v.Spec.Operation != coding.Operation || v.Spec.Validate() != nil {
			return r, domain.Denied
		}
		var plan domain.Plan
		if err := o.Main.Value(ctx, "GET", fmt.Sprintf("/v1/plans/ledger/revisions/%d", v.Revision), nil, &plan); err != nil {
			return r, err
		}
		if err := plan.Authorizes(domain.Selection{Revision: v.Revision, Digest: v.Spec.Digest()}); err != nil {
			return r, err
		}
		if plan.Spec != v.Spec || !sameKnowledgeSource(plan.KnowledgeSource, v.KnowledgeSource) {
			return r, domain.BadArtifact
		}
		if err := o.prepareApprovedKnowledge(plan); err != nil {
			return r, err
		}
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
	if current.Attempt != attempt || current.InputHash != v.InputHash || current.Issue != v.Issue || current.Revision != v.Revision ||
		current.Spec != v.Spec || !sameKnowledgeSource(current.KnowledgeSource, v.KnowledgeSource) || current.RunState != "succeeded" ||
		!domain.ValidDigest(grant.published) || current.OutputHash != grant.published ||
		current.ActualPath != domain.CodingFile(run) || current.WriteState != "written" ||
		current.Tests == nil || current.Tests.Suite != v.Spec.Suite || current.Tests.Before.Exit != 1 || current.Tests.After.Exit != 0 ||
		len(current.File) == 0 || !bytes.Equal(current.File, current.Candidate) || domain.Hash(current.File) != current.OutputHash {
		return r, domain.BadArtifact
	}
	r.Delivery = current.Delivery
	r.KnowledgeSource = current.KnowledgeSource
	return r, nil
}
