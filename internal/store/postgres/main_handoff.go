package postgres

import (
	"context"
	"crypto/subtle"
	"fmt"
	"math"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

type mainCredentialKey struct{}

type mainCredential struct {
	presented string
	bootstrap string
}

func WithMainCredential(ctx context.Context, presented, bootstrap string) context.Context {
	cred := mainCredential{presented: presented, bootstrap: bootstrap}
	return context.WithValue(ctx, mainCredentialKey{}, cred)
}

func checkMainFence(ctx context.Context, tx pgx.Tx) error {
	cred, _ := ctx.Value(mainCredentialKey{}).(mainCredential)
	if cred.presented == "" {
		return nil
	}
	_, active, _, err := currentMain(ctx, tx, cred.bootstrap)
	if err != nil {
		return err
	}
	if cred.presented != active {
		return domain.Denied
	}
	return nil
}

func (s *Store) Main(ctx context.Context, bootstrap string) (domain.Coordinator, string, error) {
	c, hash, _, err := currentMain(ctx, s.Pool, bootstrap)
	return c, hash, err
}

func (s *Store) ReplaceMain(ctx context.Context, actor, bootstrap string, h domain.MainHandoff, configuredDigests ...string) (domain.Coordinator, error) {
	var out domain.Coordinator
	if actor != "owner" {
		return out, domain.Denied
	}
	if h.ExpectedEpoch < 1 || h.ExpectedEpoch > math.MaxInt32-1 || !domain.ValidRequestKey(h.Name) || !domain.ValidDigest(h.Digest) {
		return out, domain.Invalid
	}

	bootstrapDigest := bootstrap
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockThread(ctx, tx); err != nil {
			return err
		}

		// Immutable terms record successful transitions, even after they are superseded.
		var recorded domain.Coordinator
		err := tx.QueryRow(ctx, `SELECT epoch,name FROM bean_v2_main_terms WHERE epoch=$1 AND name=$2 AND token_sha=$3`, h.ExpectedEpoch+1, h.Name, h.Digest).Scan(&recorded.Epoch, &recorded.Name)
		if err == nil {
			recorded.Thread = domain.Thread
			out = recorded
			return nil
		}
		if err != pgx.ErrNoRows {
			return err
		}

		// Configuration changes must not invalidate an exact historical receipt.
		if bootstrapDigest != "" && h.Digest == bootstrapDigest {
			return domain.Invalid
		}
		for _, digest := range configuredDigests {
			if subtle.ConstantTimeCompare([]byte(h.Digest), []byte(digest)) == 1 {
				return domain.Invalid
			}
		}
		current, _, seeded, err := currentMain(ctx, tx, bootstrapDigest)
		if err != nil {
			return err
		}
		if current.Epoch != h.ExpectedEpoch {
			return domain.Stale
		}

		var used bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM bean_v2_main_terms WHERE token_sha=$1)`, h.Digest).Scan(&used); err != nil {
			return err
		}
		if used {
			return domain.Invalid
		}

		if !seeded {
			if _, err := tx.Exec(ctx, `INSERT INTO bean_v2_main_terms(epoch,name,token_sha) VALUES (1,'main',$1)`, bootstrapDigest); err != nil {
				return err
			}
		}

		next := domain.Coordinator{
			Thread: domain.Thread,
			Name:   h.Name,
			Epoch:  current.Epoch + 1,
		}
		if _, err := tx.Exec(ctx, `INSERT INTO bean_v2_main_terms(epoch,name,token_sha) VALUES ($1,$2,$3)`, next.Epoch, next.Name, h.Digest); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO bean_v2_events(kind,actor,detail) VALUES ('main_changed','owner',$1)`, fmt.Sprintf("epoch=%d name=%s", next.Epoch, next.Name)); err != nil {
			return err
		}
		out = next
		return nil
	})
	return out, err
}

func currentMain(ctx context.Context, q queryer, bootstrapDigest string) (domain.Coordinator, string, bool, error) {
	var c domain.Coordinator
	c.Thread = domain.Thread

	err := q.QueryRow(ctx, `SELECT epoch,name,token_sha FROM bean_v2_main_terms ORDER BY epoch DESC LIMIT 1`).Scan(&c.Epoch, &c.Name, &bootstrapDigest)
	if err == nil {
		return c, bootstrapDigest, true, nil
	}
	if err != pgx.ErrNoRows {
		return domain.Coordinator{}, "", false, err
	}
	return domain.Coordinator{
		Thread: domain.Thread,
		Name:   "main",
		Epoch:  1,
	}, bootstrapDigest, false, nil
}
