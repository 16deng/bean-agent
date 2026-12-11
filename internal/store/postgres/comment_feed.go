package postgres

import (
	"context"

	"github.com/16deng/bean-agent/internal/domain"
)

func (s *Store) Comments(ctx context.Context) (domain.CommentFeed, error) {
	feed := domain.CommentFeed{Thread: domain.Thread, Comments: []domain.CommentEntry{}}
	rows, err := s.Pool.Query(ctx, `SELECT id, actor, detail FROM bean_events WHERE kind='comment' ORDER BY id DESC LIMIT 50`)
	if err != nil {
		return domain.CommentFeed{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var entry domain.CommentEntry
		if err := rows.Scan(&entry.ID, &entry.Actor, &entry.Body); err != nil {
			return domain.CommentFeed{}, err
		}
		feed.Comments = append(feed.Comments, entry)
	}
	if err := rows.Err(); err != nil {
		return domain.CommentFeed{}, err
	}
	return feed, nil
}
