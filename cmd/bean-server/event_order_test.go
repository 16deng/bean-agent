package main

import (
	"context"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/store/postgres"
)

// Both inserts use the same SQL shape as pre-feed versions of BeanAgent.
func TestDiscussionEventCommitOrder(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		name := "commit"
		if rollback {
			name = "rollback"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			s, err := postgres.Open(ctx, database(t))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			first, err := s.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer first.Rollback(ctx)
			const insert = "INSERT INTO bean_events(kind,actor,detail) VALUES('comment','main',$1)"
			if _, err = first.Exec(ctx, insert, "first"); err != nil {
				t.Fatal(err)
			}

			pid := make(chan int, 1)
			result := make(chan error, 1)
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				conn, err := s.Pool.Acquire(ctx)
				if err != nil {
					result <- err
					return
				}
				defer conn.Release()
				pid <- int(conn.Conn().PgConn().PID())
				_, err = conn.Exec(ctx, insert, "second")
				result <- err
			}()
			defer func() {
				_ = first.Rollback(ctx)
				<-finished
			}()
			var later int
			select {
			case later = <-pid:
			case err := <-result:
				t.Fatalf("second connection failed: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}

			// Observe the actual lock, rather than relying on scheduler timing.
			for {
				var waiting bool
				err = s.Pool.QueryRow(ctx, "SELECT $1::int = ANY(pg_blocking_pids($2::int))", int(first.Conn().PgConn().PID()), later).Scan(&waiting)
				if err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				select {
				case err := <-result:
					t.Fatalf("later insert bypassed pending writer: %v", err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(5 * time.Millisecond):
				}
			}
			empty, err := s.Events(ctx, 0)
			if err != nil || empty.Watermark != 0 || empty.NextAfter != 0 || empty.More || len(empty.Events) != 0 {
				t.Fatalf("reader observed an unfinished transaction: %+v, %v", empty, err)
			}
			want := int64(2)
			if rollback {
				err = first.Rollback(ctx)
				want = 1
			} else {
				err = first.Commit(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := <-result; err != nil {
				t.Fatal(err)
			}
			page, err := s.Events(ctx, empty.NextAfter)
			if err != nil || page.Watermark != want || page.NextAfter != want || int64(len(page.Events)) != want || page.More {
				t.Fatalf("invalid committed page: %+v, %v", page, err)
			}
			for i, ev := range page.Events {
				if ev.Seq != int64(i+1) || ev.Kind != "comment" {
					t.Fatal(page.Events)
				}
			}
			var last string
			if err = s.Pool.QueryRow(ctx, "SELECT detail FROM bean_events WHERE thread_seq=$1", want).Scan(&last); err != nil || last != "second" {
				t.Fatal("later writer did not own final position", last, err)
			}
		})
	}
}
