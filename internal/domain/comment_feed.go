package domain

type CommentEntry struct {
	ID    int64  `json:"id"`
	Actor string `json:"actor"`
	Body  string `json:"body"`
}

type CommentFeed struct {
	Thread   string         `json:"thread_id"`
	Comments []CommentEntry `json:"comments"`
}
