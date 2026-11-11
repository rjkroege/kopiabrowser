package session

// Measuring the working-set loss windows W2 and W3 (prompts/162, from
// prompts/147 Findings §1). Nothing here redelivers a lost change: it only
// makes each loss countable, so the user can decide on 147's change journal
// from real numbers.
//
// W2, drain before finish: workingset.changes drains the pending sets into a
// reply. If the reply never reaches fileproviderd, the change is gone. The
// header (NSFileProviderReplicatedExtension.h, working set) says "the system
// will only ask for changes from the last requested sync anchor or the last
// returned sync anchor", and the anchor only moves on a non-empty reply. So a
// request from an anchor older than the newest one we built means the replies
// after it were lost. The feed answers that request with a FeedGap carrying
// the counts of the last reply built (metaFeedLastReply).
//
// W3, a session killed after a rebase: the rebase persists AdvanceBase at
// once, but its changes wait in memory until the feed drains them, a page at a
// time (prompts/161). The feed keeps metaFeedOwed current: how many IDs it
// still owes, and how many of those a rebase marked. Session.close clears it
// (the pending sets are persisted instead, prompts/160). An open that finds it
// set after a non-graceful exit reports it once as lostAtCrash. A rebase reply
// lost after its drain is a W2 gap with FromRebase > 0.

import (
	"encoding/json"
	"log"
	"strconv"
)

const (
	// metaFeedLastReply: feedReply JSON for the last non-empty reply,
	// written before its anchor is flushed (bumpChangeAnchor).
	metaFeedLastReply = "feedLastReply"
	// metaFeedOwed: FeedLoss JSON of what the pending sets hold, or empty.
	metaFeedOwed = "feedOwed"
)

// FeedGap is a request from an anchor other than the newest one the feed
// built. Behind (From < Built) means the replies after From never reached
// fileproviderd: a W2 hit. Updated, Removed and FromRebase are the counts of
// the last reply built (anchor Built); FromRebase > 0 makes it a W3 hit too.
// Ahead (From > Built) means fileproviderd holds an anchor this store never
// handed out (a store reset): not a loss we can count.
type FeedGap struct {
	From       string `json:"from"`
	Built      string `json:"built"`
	Ahead      bool   `json:"ahead,omitempty"`
	Updated    int    `json:"updated"`
	Removed    int    `json:"removed"`
	FromRebase int    `json:"fromRebase"`
}

// FeedLoss counts working-set changes owed to fileproviderd: the pending sets
// at a non-graceful exit (W3 when FromRebase > 0).
type FeedLoss struct {
	Updated    int `json:"updated"`
	Removed    int `json:"removed"`
	FromRebase int `json:"fromRebase"`
}

// feedReply is metaFeedLastReply's value.
type feedReply struct {
	Anchor     string `json:"anchor"`
	Updated    int    `json:"updated"`
	Removed    int    `json:"removed"`
	FromRebase int    `json:"fromRebase"`
}

// checkFeedGap compares the anchor fileproviderd asks from with the newest
// one built. Call it before the reply is built. nil when from is empty (no
// anchor yet) or not ours (not a decimal generation), or current.
func (s *Session) checkFeedGap(from string) *FeedGap {
	if from == "" {
		return nil
	}

	f, err := strconv.ParseInt(from, 10, 64)
	if err != nil {
		return nil
	}

	built := s.currentChangeAnchor()

	b, err := strconv.ParseInt(built, 10, 64)
	if err != nil || f == b {
		return nil
	}

	g := &FeedGap{From: from, Built: built, Ahead: f > b}

	if g.Ahead {
		log.Printf("[%s] FEED GAP (prompts/162): fileproviderd asked from anchor %s, ahead of the newest built %s (store reset?)", tag, from, built)

		return g
	}

	var last feedReply
	if v := s.st.GetMeta(metaFeedLastReply); v != "" && json.Unmarshal([]byte(v), &last) == nil && last.Anchor == built {
		g.Updated, g.Removed, g.FromRebase = last.Updated, last.Removed, last.FromRebase
	}

	log.Printf("[%s] FEED GAP (prompts/162 W2%s): fileproviderd asked from anchor %s, but replies up to %s were built; lost: last reply %s carried %d updated, %d removed (%d from a rebase)",
		tag, w3Tag(g.FromRebase), from, built, built, g.Updated, g.Removed, g.FromRebase)

	return g
}

func w3Tag(fromRebase int) string {
	if fromRebase > 0 {
		return ", W3"
	}

	return ""
}

// noteFromRebase records ids as marked by a rebase.
func (s *Session) noteFromRebase(ids ...string) {
	if len(ids) == 0 {
		return
	}

	s.muUpd.Lock()
	if s.fromRebase == nil {
		s.fromRebase = map[string]bool{}
	}

	for _, id := range ids {
		s.fromRebase[id] = true
	}

	s.rebaseMarked += len(ids)
	s.muUpd.Unlock()

	s.noteOwed()
}

// takeRebaseMarked returns how many IDs a rebase marked since the last call.
func (s *Session) takeRebaseMarked() int {
	s.muUpd.Lock()
	defer s.muUpd.Unlock()

	n := s.rebaseMarked
	s.rebaseMarked = 0

	return n
}

// drainedFromRebase counts the drained IDs a rebase marked and forgets them.
func (s *Session) drainedFromRebase(ids ...[]string) int {
	s.muUpd.Lock()
	defer s.muUpd.Unlock()

	n := 0

	for _, set := range ids {
		for _, id := range set {
			if s.fromRebase[id] {
				n++

				delete(s.fromRebase, id)
			}
		}
	}

	return n
}

// owedLocked is metaFeedOwed's value for the pending sets. muUpd held.
func (s *Session) owedLocked() string {
	if len(s.itemUpd) == 0 && len(s.itemDel) == 0 {
		return ""
	}

	n := 0

	for id := range s.fromRebase {
		if s.itemUpd[id] || s.itemDel[id] {
			n++
		}
	}

	data, err := json.Marshal(FeedLoss{Updated: len(s.itemUpd), Removed: len(s.itemDel), FromRebase: n})
	if err != nil {
		return ""
	}

	return string(data)
}

// noteOwed writes metaFeedOwed when it changed. The drain persists it within
// milliseconds; a reply's own flush (bumpChangeAnchor) covers it too.
func (s *Session) noteOwed() {
	if s.st == nil {
		return
	}

	s.muOwed.Lock()
	defer s.muOwed.Unlock()

	s.muUpd.Lock()
	v := s.owedLocked()
	s.muUpd.Unlock()

	if v == s.owedLast {
		return
	}

	s.owedLast = v
	s.st.SetMeta(metaFeedOwed, v)
}

// checkFeedLostAtOpen reports, after a non-graceful exit, what the previous
// session still owed fileproviderd (lostAtCrash), and clears the key. Call it
// at open, before loadPendingChanges.
func (s *Session) checkFeedLostAtOpen(graceful bool) {
	v := s.st.GetMeta(metaFeedOwed)
	if v == "" {
		return
	}

	s.st.SetMeta(metaFeedOwed, "")

	if graceful {
		return
	}

	var l FeedLoss
	if err := json.Unmarshal([]byte(v), &l); err != nil {
		log.Printf("[%s] repo.open: unreadable %s %q: %v", tag, metaFeedOwed, v, err)
		return
	}

	s.lostAtCrash = &l
	log.Printf("[%s] FEED LOST AT CRASH (prompts/162%s): the previous session died owing %d updated, %d removed (%d from a rebase)",
		tag, w3Tag(l.FromRebase), l.Updated, l.Removed, l.FromRebase)
}
