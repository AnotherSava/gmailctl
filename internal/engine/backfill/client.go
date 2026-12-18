package backfill

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"google.golang.org/api/gmail/v1"
	"google.golang.org/api/googleapi"

	"github.com/mbrt/gmailctl/internal/errors"
)

const (
	gmailUser = "me"
	// MaxBatchModify is the most message IDs messages.batchModify accepts in
	// one call.
	MaxBatchModify = 1000
	listPageSize   = 500

	maxAttempts  = 6
	firstBackoff = time.Second
)

// Client reads and changes messages through the Gmail API. It needs a
// service authorized with the gmail.modify scope.
type Client struct {
	svc *gmail.Service
}

// NewClient wraps a Gmail service.
func NewClient(svc *gmail.Service) *Client {
	return &Client{svc: svc}
}

// Search returns the IDs of all messages matching a Gmail search query and
// carrying every one of the given label IDs, leaving out Spam and Trash.
//
// Listing costs 5 quota units per page of 500 messages, while reading one
// message's labels with messages.get costs 20, so label state is read
// through label-restricted searches rather than message by message.
func (c *Client) Search(ctx context.Context, query string, labelIDs ...string) ([]string, error) {
	var ids []string
	pageToken := ""
	for {
		var resp *gmail.ListMessagesResponse
		err := withRetry(ctx, func() error {
			call := c.svc.Users.Messages.List(gmailUser).
				Q(query).
				IncludeSpamTrash(false).
				MaxResults(listPageSize).
				LabelIds(labelIDs...).
				Fields("messages/id", "nextPageToken").
				Context(ctx)
			if pageToken != "" {
				call = call.PageToken(pageToken)
			}
			var err error
			resp, err = call.Do()
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("searching %q: %w", query, err)
		}
		for _, m := range resp.Messages {
			ids = append(ids, m.Id)
		}
		if resp.NextPageToken == "" {
			return ids, nil
		}
		pageToken = resp.NextPageToken
	}
}

// LabelIDs returns the IDs of every label in the mailbox, system labels
// included; api.GmailAPI.ListLabels keeps only user labels.
func (c *Client) LabelIDs(ctx context.Context) (map[string]bool, error) {
	var resp *gmail.ListLabelsResponse
	err := withRetry(ctx, func() error {
		var err error
		resp, err = c.svc.Users.Labels.List(gmailUser).Fields("labels/id").Context(ctx).Do()
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("listing labels: %w", err)
	}
	res := make(map[string]bool, len(resp.Labels))
	for _, l := range resp.Labels {
		res[l.Id] = true
	}
	return res, nil
}

// Modify adds and removes labels on up to MaxBatchModify messages.
func (c *Client) Modify(ctx context.Context, ids, add, remove []string) error {
	if len(ids) > MaxBatchModify {
		return fmt.Errorf("%d messages in one batch, the limit is %d", len(ids), MaxBatchModify)
	}
	return withRetry(ctx, func() error {
		return c.svc.Users.Messages.BatchModify(gmailUser, &gmail.BatchModifyMessagesRequest{
			Ids:            ids,
			AddLabelIds:    add,
			RemoveLabelIds: remove,
		}).Context(ctx).Do()
	})
}

func withRetry(ctx context.Context, call func() error) error {
	delay := firstBackoff
	for attempt := 1; ; attempt++ {
		err := call()
		if err == nil || attempt == maxAttempts || !isRetryable(err) {
			return err
		}
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
		delay *= 2
	}
}

func isRetryable(err error) bool {
	var gerr *googleapi.Error
	if !errors.As(err, &gerr) {
		return false
	}
	switch gerr.Code {
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	case http.StatusForbidden:
		for _, e := range gerr.Errors {
			if e.Reason == "rateLimitExceeded" || e.Reason == "userRateLimitExceeded" {
				return true
			}
		}
	}
	return false
}
