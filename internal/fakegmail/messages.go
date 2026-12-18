package fakegmail

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"sync"

	gmailv1 "google.golang.org/api/gmail/v1"

	"github.com/mbrt/gmailctl/internal/stringset"
)

const (
	maxListPageSize = 500
	maxBatchModify  = 1000
)

// Mailbox holds the messages served by the fake.
//
// The fake does not evaluate Gmail search syntax: each query a test expects
// is registered with SetQuery together with the messages it matches.
type Mailbox struct {
	m                sync.Mutex
	labels           map[string]stringset.Set
	queries          map[string][]string
	batchModifyCalls int
}

// NewMailbox returns an empty mailbox.
func NewMailbox() *Mailbox {
	return &Mailbox{
		labels:  map[string]stringset.Set{},
		queries: map[string][]string{},
	}
}

// AddMessage adds a message with the given label IDs.
func (mb *Mailbox) AddMessage(id string, labelIDs ...string) {
	mb.m.Lock()
	defer mb.m.Unlock()
	mb.labels[id] = stringset.New(labelIDs...)
}

// DeleteMessage deletes a message forever, so batchModify rejects its ID.
func (mb *Mailbox) DeleteMessage(id string) {
	mb.m.Lock()
	defer mb.m.Unlock()
	delete(mb.labels, id)
}

// SetQuery registers the messages a search query matches, in result order.
// Gmail leaves Spam and Trash out of search results unless asked, and so does
// the fake.
func (mb *Mailbox) SetQuery(query string, ids ...string) {
	mb.m.Lock()
	defer mb.m.Unlock()
	mb.queries[query] = ids
}

// Labels returns the sorted label IDs of a message.
func (mb *Mailbox) Labels(id string) []string {
	mb.m.Lock()
	defer mb.m.Unlock()
	return sortedLabels(mb.labels[id])
}

// BatchModifyCalls returns how many batchModify requests succeeded.
func (mb *Mailbox) BatchModifyCalls() int {
	mb.m.Lock()
	defer mb.m.Unlock()
	return mb.batchModifyCalls
}

func hasAll(s stringset.Set, labelIDs []string) bool {
	for _, l := range labelIDs {
		if !s.Has(l) {
			return false
		}
	}
	return true
}

func sortedLabels(s stringset.Set) []string {
	res := s.ToSlice()
	sort.Strings(res)
	return res
}

func (g *gmailServer) HandleMessagesList(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	q := r.URL.Query()

	pageSize := 100
	if v := q.Get("maxResults"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeErr(w, statusError{http.StatusBadRequest, fmt.Errorf("invalid maxResults %q", v)})
			return
		}
		pageSize = min(n, maxListPageSize)
	}
	offset := 0
	if v := q.Get("pageToken"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			writeErr(w, statusError{http.StatusBadRequest, fmt.Errorf("invalid pageToken %q", v)})
			return
		}
		offset = n
	}
	includeSpamTrash := q.Get("includeSpamTrash") == "true"

	mb := g.mailbox
	mb.m.Lock()
	var matched []string
	for _, id := range mb.queries[q.Get("q")] {
		lbs, ok := mb.labels[id]
		if !ok {
			continue
		}
		if !includeSpamTrash && (lbs.Has("SPAM") || lbs.Has("TRASH")) {
			continue
		}
		if !hasAll(lbs, q["labelIds"]) {
			continue
		}
		matched = append(matched, id)
	}
	mb.m.Unlock()

	resp := &gmailv1.ListMessagesResponse{ResultSizeEstimate: int64(len(matched))}
	end := min(offset+pageSize, len(matched))
	for _, id := range matched[min(offset, end):end] {
		resp.Messages = append(resp.Messages, &gmailv1.Message{Id: id, ThreadId: id})
	}
	if end < len(matched) {
		resp.NextPageToken = strconv.Itoa(end)
	}
	writeResponse(w, resp)
}

func (g *gmailServer) HandleMessagesBatchModify(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()

	var req gmailv1.BatchModifyMessagesRequest
	if err := readRequest(&req, r.Body); err != nil {
		writeErr(w, err)
		return
	}
	if len(req.Ids) > maxBatchModify {
		writeErr(w, statusError{http.StatusBadRequest,
			fmt.Errorf("too many ids: %d > %d", len(req.Ids), maxBatchModify)})
		return
	}
	if err := g.checkLabelIDs(append(append([]string{}, req.AddLabelIds...), req.RemoveLabelIds...)); err != nil {
		writeErr(w, err)
		return
	}

	mb := g.mailbox
	mb.m.Lock()
	defer mb.m.Unlock()
	for _, id := range req.Ids {
		if _, ok := mb.labels[id]; !ok {
			writeErr(w, statusError{http.StatusBadRequest, fmt.Errorf("invalid message id %q", id)})
			return
		}
	}
	for _, id := range req.Ids {
		lbs := mb.labels[id]
		for _, l := range req.AddLabelIds {
			lbs.Add(l)
		}
		for _, l := range req.RemoveLabelIds {
			lbs.Remove(l)
		}
	}
	mb.batchModifyCalls++
}

func (g *gmailServer) checkLabelIDs(ids []string) error {
	g.m.Lock()
	defer g.m.Unlock()
	for _, id := range ids {
		if _, ok := g.labels[id]; !ok {
			return statusError{http.StatusBadRequest, fmt.Errorf("invalid label %q", id)}
		}
	}
	return nil
}
