package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io/fs"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Run the base migrations in an isolated schema before adding the device tables.
func TestDeviceUpgradeAndLifecycle(t *testing.T) {
	dsn := os.Getenv("BEAN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("BEAN_TEST_DATABASE_URL is not configured")
	}
	u, err := url.Parse(dsn)
	if err != nil || u == nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatal("expected a PostgreSQL URL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal("unexpected PostgreSQL or Store failure")
		}
	}
	var suffix [16]byte
	_, err = rand.Read(suffix[:])
	must(err)
	schema := "bean_device_test_" + hex.EncodeToString(suffix[:])
	admin, err := pgxpool.New(ctx, dsn)
	must(err)
	defer admin.Close()
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	must(err)
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if _, err := admin.Exec(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error("failed to clean up private test schema")
		}
	}()
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	privateDSN := u.String()
	base, err := pgxpool.New(ctx, privateDSN)
	must(err)
	defer base.Close()
	files, err := fs.Glob(migrations, "*.sql")
	must(err)
	must(pgx.BeginFunc(ctx, base, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(1760123401)"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "CREATE TABLE bean_migrations (name text PRIMARY KEY)"); err != nil {
			return err
		}
		for _, name := range files {
			if name == "device_001.sql" {
				continue
			}
			b, err := migrations.ReadFile(name)
			if err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, string(b)); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, "INSERT INTO bean_migrations VALUES ($1)", name); err != nil {
				return err
			}
		}
		return nil
	}))
	var before, after int
	must(base.QueryRow(ctx, "SELECT latest FROM bean_v2_thread").Scan(&before))
	s, err := Open(ctx, privateDSN)
	must(err)
	defer s.Close()
	must(s.Pool.QueryRow(ctx, "SELECT latest FROM bean_v2_thread").Scan(&after))
	if before != after {
		t.Fatal("upgrade changed the existing ledger")
	}
	var count int
	must(s.Pool.QueryRow(ctx, "SELECT count(*) FROM bean_migrations").Scan(&count))
	if count != len(files) {
		t.Fatal("upgrade did not preserve and extend migration history")
	}
	reopened, err := Open(ctx, privateDSN)
	must(err)
	reopened.Close()

	issue := func(device string) domain.PairCode {
		t.Helper()
		p, err := s.PairCode(ctx, "owner", device, 0)
		must(err)
		if p.Device != device || !domain.ValidDigest(p.Code) || !domain.ValidDigest(p.Generation) || p.Generation == p.Code {
			t.Fatal("invalid invite envelope")
		}
		return p
	}
	redeem := func(p domain.PairCode) domain.DeviceSession {
		t.Helper()
		d, err := s.Redeem(ctx, p.Code)
		must(err)
		if d.Thread != domain.Thread || d.Device != p.Device || d.Generation != p.Generation || !domain.ValidDigest(d.Ticket) || d.Ticket == p.Generation || d.Ticket == p.Code {
			t.Fatal("invalid session envelope")
		}
		return d
	}
	invalid := func(p domain.PairCode) {
		t.Helper()
		if d, err := s.Redeem(ctx, p.Code); err != domain.InvalidPairing || d != (domain.DeviceSession{}) {
			t.Fatal("invalid invite did not fail without an envelope")
		}
	}
	a := issue("A")
	type result struct {
		session domain.DeviceSession
		err     error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			d, err := s.Redeem(ctx, a.Code)
			results <- result{d, err}
		}()
	}
	close(start)
	var winner domain.DeviceSession
	wins, rejected := 0, 0
	for i := 0; i < 2; i++ {
		r := <-results
		switch {
		case r.err == nil:
			winner = r.session
			wins++
		case r.err == domain.InvalidPairing && r.session == (domain.DeviceSession{}):
			rejected++
		default:
			t.Fatal("unexpected concurrent redemption result")
		}
	}
	must(s.Pool.QueryRow(ctx, "SELECT count(*) FROM bean_devices WHERE device='A'").Scan(&count))
	if wins != 1 || rejected != 1 || count != 1 || winner.Device != "A" || winner.Thread != domain.Thread || winner.Generation != a.Generation || winner.Ticket == "" {
		t.Fatal("concurrent redemption did not create exactly one identity")
	}
	var inviteHash, ticketHash string
	must(s.Pool.QueryRow(ctx, "SELECT hash FROM bean_pairing_codes WHERE device='A'").Scan(&inviteHash))
	must(s.Pool.QueryRow(ctx, "SELECT hash FROM bean_devices WHERE device='A'").Scan(&ticketHash))
	if inviteHash != domain.Hash([]byte(a.Code)) || ticketHash != domain.Hash([]byte(winner.Ticket)) {
		t.Fatal("credentials were not persisted as canonical digests")
	}
	if p, err := s.PairCode(ctx, "owner", "A", 1); err != domain.AlreadyPaired || p != (domain.PairCode{}) {
		t.Fatal("active device was issued another invite")
	}
	b := redeem(issue("B"))
	for _, actor := range []string{"main", "worker"} {
		if p, err := s.PairCode(ctx, actor, "A", 0); err != domain.Denied || p != (domain.PairCode{}) {
			t.Fatal("non-owner issued an invite")
		}
		if s.RevokeDevice(ctx, actor, "A", a.Generation) != domain.Denied {
			t.Fatal("non-owner revoked a device")
		}
	}
	for _, ttl := range []int{-1, 301} {
		if p, err := s.PairCode(ctx, "owner", "new", ttl); err != domain.Invalid || p != (domain.PairCode{}) {
			t.Fatal("invalid TTL was accepted")
		}
	}
	must(s.RevokeDevice(ctx, "owner", "A", a.Generation))
	var first, second time.Time
	must(s.Pool.QueryRow(ctx, "SELECT revoked_at FROM bean_devices WHERE device='A'").Scan(&first))
	must(s.RevokeDevice(ctx, "owner", "A", a.Generation))
	must(s.Pool.QueryRow(ctx, "SELECT revoked_at FROM bean_devices WHERE device='A'").Scan(&second))
	if !first.Equal(second) {
		t.Fatal("repeat revocation changed the original timestamp")
	}
	if s.RevokeDevice(ctx, "owner", "unknown", a.Generation) != domain.Missing ||
		s.RevokeDevice(ctx, "owner", "A", domain.Hash([]byte("unissued generation"))) != domain.Missing ||
		s.RevokeDevice(ctx, "owner", "A", b.Generation) != domain.Missing {
		t.Fatal("unknown or cross-device generation did not return not found")
	}
	for _, ticket := range []string{"", winner.Ticket} {
		if d, err := s.Device(ctx, ticket); err != domain.InvalidDeviceTicket || d != (domain.DeviceIdentity{}) {
			t.Fatal("empty or revoked ticket authenticated")
		}
	}
	pending := issue("pending")
	must(s.RevokeDevice(ctx, "owner", "pending", pending.Generation))
	must(s.RevokeDevice(ctx, "owner", "pending", pending.Generation))
	invalid(pending)
	expired := issue("expired")
	_, err = s.Pool.Exec(ctx, "UPDATE bean_pairing_codes SET expires_at=clock_timestamp()-interval '1 second' WHERE device='expired'")
	must(err)
	invalid(expired)
	old := issue("A")
	replacement := issue("A")
	if replacement.Generation == old.Generation || replacement.Generation == a.Generation {
		t.Fatal("issuance reused a generation")
	}
	invalid(old)
	// Replaying a revoke must find the original row, not the newer pending invite.
	must(s.RevokeDevice(ctx, "owner", "A", a.Generation))
	must(s.RevokeDevice(ctx, "owner", "A", old.Generation))
	newA := redeem(replacement)
	invalid(replacement)
	// The same replays must also leave the newer active ticket alone.
	must(s.RevokeDevice(ctx, "owner", "A", a.Generation))
	must(s.RevokeDevice(ctx, "owner", "A", old.Generation))
	if _, err := s.Device(ctx, winner.Ticket); err != domain.InvalidDeviceTicket {
		t.Fatal("re-pairing revived an old ticket")
	}
	for _, session := range []domain.DeviceSession{newA, b} {
		d, err := s.Device(ctx, session.Ticket)
		must(err)
		if d.Device != session.Device || d.Thread != domain.Thread || d.Role != "worker" {
			t.Fatal("unexpected active device identity")
		}
	}
}
