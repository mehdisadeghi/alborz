package search

import (
	"context"
	"errors"
	"time"
)

// ErrUnsupportedQuery is returned when the index cannot answer a query exactly;
// the caller answers it from upstream instead.
var ErrUnsupportedQuery = errors.New("search: the index cannot answer this query")

// Document is one message as the index keeps it. Body is plain text extracted
// from the message and its attachments before indexing.
type Document struct {
	Account       string
	Folder        string
	UIDValidity   uint32
	UID           uint32
	Date          time.Time
	Size          int64
	Subject       string
	From, To      string
	Cc, Bcc       string
	ListID        string
	HasAttachment bool
	Body          string
	// Append keeps a stored doc's body and adds this one's, so opening a
	// single part never drops the rest of the message from the index.
	Append bool
}

// Hit is one indexed message a query matched, best score first.
type Hit struct {
	Account     string
	Folder      string
	UIDValidity uint32
	UID         uint32
	Date        time.Time
	Subject     string
	From        string
	// Snippet is a short body excerpt when the local index answered a search.
	Snippet string
	Score   float64
}

// Index answers queries from what alborz has indexed, without asking the
// mail server. Implementations own their own storage namespace.
type Index interface {
	IndexMessage(ctx context.Context, doc Document) error
	IndexMessages(ctx context.Context, docs []Document) error
	// Search returns every match; ErrUnsupportedQuery when a key or value is
	// outside what the index can answer exactly.
	Search(ctx context.Context, account string, q Query) ([]Hit, error)
	// DeleteAccount drops everything the index holds for the account.
	DeleteAccount(ctx context.Context, account string) error
	// Documents returns every stored document (metadata and capped text) for the
	// account, for corpus consumers such as RAG. Implementations may cap the
	// result; reaching the cap returns the partial set with a non-nil error.
	Documents(ctx context.Context, account string) ([]Document, error)
}
