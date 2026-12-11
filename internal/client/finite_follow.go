package client

import (
	"context"
	"errors"
	"math"
	"net/http"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

// WaitForFollow watches the persisted discussion from the beginning so a
// restart can recover both an unseen delivery and a previously stored receipt.
func (c Client) WaitForFollow(ctx context.Context, in domain.FollowClaimInput) (domain.FollowResult, error) {
	if in.Revision < 1 || in.Revision > math.MaxInt32 || in.ExpectedRun < 1 ||
		in.ExpectedEpoch < 1 || in.ExpectedEpoch > math.MaxInt32 {
		return domain.FollowResult{}, domain.Invalid
	}
	var after int64
	delivered := false
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if !delivered {
			page, err := c.Events(ctx, after)
			if err == nil {
				after = page.NextAfter
				for _, event := range page.Events {
					if event.Kind == "delivered" && event.Revision == in.Revision && event.Run == int64(in.ExpectedRun) {
						delivered = true
						break
					}
				}
				if page.More && !delivered {
					continue
				}
			} else if !errors.Is(err, ErrNoReply) {
				return domain.FollowResult{}, err
			}
		}
		if delivered {
			result, err := c.claimFollow(ctx, in)
			if err == nil || (!errors.Is(err, ErrNoReply) && !errors.Is(err, domain.FollowObservationBlocked)) {
				return result, err
			}
		}
		select {
		case <-ctx.Done():
			return domain.FollowResult{}, ctx.Err()
		case <-ticker.C:
		}
	}
	return domain.FollowResult{}, ctx.Err()
}

func (c Client) claimFollow(ctx context.Context, in domain.FollowClaimInput) (domain.FollowResult, error) {
	raw, err := c.call(ctx, http.MethodPost, "/v1/threads/ledger/follow-claim", in, http.StatusOK)
	var result domain.FollowResult
	if err != nil {
		return result, err
	}
	var replayed *bool
	if !exactFields(raw, map[string]any{
		"revision": &result.Revision, "plan_sha256": &result.PlanDigest, "run_id": &result.Run,
		"attempt_id": &result.Attempt, "candidate_sha256": &result.CandidateDigest,
		"main_name": &result.MainName, "main_epoch": &result.MainEpoch,
		"observation_source": &result.ObservationSource, "checked_at": &result.CheckedAt,
		"phase": &result.Phase, "replayed": &replayed,
	}) || replayed == nil || result.Revision != in.Revision || result.Run != in.ExpectedRun ||
		result.MainEpoch < 1 || result.MainEpoch > in.ExpectedEpoch || (!*replayed && result.MainEpoch != in.ExpectedEpoch) ||
		!domain.ValidDigest(result.PlanDigest) || !domain.ValidDigest(result.CandidateDigest) ||
		!domain.ValidRequestKey(result.Attempt) || !domain.ValidRequestKey(result.MainName) ||
		!domain.ValidRequestKey(result.ObservationSource) || result.CheckedAt.IsZero() || result.Phase != "verified" {
		return domain.FollowResult{}, domain.BadArtifact
	}
	result.Replayed = *replayed
	return result, nil
}
