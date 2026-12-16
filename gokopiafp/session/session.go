// Package session implements the operation layer behind the C FFI
// (prompts/design.md §3-Q2): a handle registry of open domain sessions and the
// JSON-multiplexed dispatch that kfp_call exposes. It is plain Go so the
// entire op surface is unit-testable without cgo; gokopiafp/ffi is a thin
// wrapper over Manager.
package session

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/prefetch"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// Error codes in the {"error":{"code":…,"message":…}} envelope.
const (
	CodeInvalidRequest = "invalid-request"
	CodeUnknownOp      = "unknown-op"
	CodeBadHandle      = "bad-handle"
	CodeNotFound       = "not-found"
	CodeReadOnly       = "read-only"
	CodeUnimplemented  = "unimplemented"
	CodeOpFailed       = "op-failed"
	// Distinguished from CodeOpFailed (session/ops.go) so Swift maps them to
	// permanent, non-retryable NSFileProviderError codes instead of the
	// generic op-failed default (.serverUnreachable) — a 2026-08-11 incident
	// showed that default causing fileproviderd to treat a deterministic
	// rejection as transient and retry indefinitely with backoff, which never
	// resolves on its own and (per Apple's docs) can itself trigger repeated
	// full reconciliation.
	CodeNotEmpty      = "not-empty"
	CodeAlreadyExists = "already-exists"
	// A request that can never succeed (prompts/153): a move that would make
	// a cycle or put the item under a file or a deleted directory, or a
	// delete of the root. Swift: .cannotSynchronize, or .deletionRejected on
	// deleteItem.
	CodeRefused = "refused"
	// Distinct open-failure codes so Swift can present actionable messages
	// (design P8 error paths).
	CodeBadPassword  = "bad-password"
	CodeRepoNotFound = "repo-not-found"
	CodeUnreachable  = "repo-unreachable"
	// The domain's backing content is gone from the repository: a pinned
	// manifest was deleted, or a live source has no snapshots left
	// (prompts/075). Permanent until the user removes the domain, so Swift
	// must not map it to a retryable error.
	CodeBackingGone = "backing-gone"
	// A request.cancel ended the call (prompts/190): package.materialize
	// and content.ensure, whose caller (fileproviderd, or a Provider that
	// died) no longer wants the result. Swift: NSUserCancelledError.
	CodeCanceled = "canceled"
)

// kfp_read error returns (negative; 0 and positive are byte counts).
const (
	ReadErrInternal  = -1
	ReadErrBadHandle = -2
	ReadErrNotFound  = -3
	ReadErrNotFile   = -4
	ReadErrIO        = -5
	// ReadErrGone: the file's content object is no longer in the repository
	// (maintenance collected it after its snapshots were deleted,
	// prompts/075). Permanent, unlike ReadErrIO.
	ReadErrGone = -6
)

// repoBackend is the slice of *gokopiafp.Repo the session depends on. It exists
// as a seam so tests can substitute an in-memory fake; production always assigns
// a real *gokopiafp.Repo (which satisfies every method). Because it embeds
// ReadDir it also satisfies gokopiafp.DirReader, so the rebase call site passes
// s.repo straight through with no extra method.
type repoBackend interface {
	ReadDir(ctx context.Context, dirEntryJSON []byte) ([][]byte, error)
	ReadFile(ctx context.Context, deJSON []byte, offset int64, buf []byte) (int, error)
	ReadSymlink(ctx context.Context, deJSON []byte) (string, error)
	ManifestRoot(ctx context.Context, manifestID string) ([]byte, error)
	LoadManifestInfo(ctx context.Context, manifestID string) (gokopiafp.ManifestInfo, error)
	ListSnapshotManifests(ctx context.Context, source string) ([]gokopiafp.ManifestInfo, error)
	LatestSnapshot(ctx context.Context, source string) (gokopiafp.ManifestInfo, error)
	Refresh(ctx context.Context) error
	CreateSnapshot(ctx context.Context, st *store.Store, source, trigger string, rec *stats.Recorder) (gokopiafp.SnapshotResult, error)
	CreateSnapshotHolding(ctx context.Context, st *store.Store, source, trigger string, rec *stats.Recorder, held map[string]bool) (gokopiafp.SnapshotResult, error)
	Materialize(ctx context.Context, st *store.Store, id, destDir string) error
	Close(ctx context.Context) error
}

// Session is one open domain: repository + metadata store + stats.
type Session struct {
	// stateDir and openKey identify what this session was opened for, so a
	// second repo.open of the same domain (its Provider restarted while the
	// KopiaWriter process kept the session) adopts it instead of opening
	// the same store.bbolt twice (prompts/124 writer).
	stateDir string
	openKey  string
	// detachedAt is when the session's Provider let go of it (repo.detach,
	// prompts/156); zero while a Provider holds it. Guarded by Manager.mu.
	// reapIdle closes a session detached for idleCloseAfter.
	detachedAt time.Time
	// handle is set once the Manager registers the session; events carry it
	// so the writer routes each one to the Provider that owns the session.
	handle atomic.Uint64

	repo     repoBackend
	st       *store.Store
	rec      *stats.Recorder
	source   string
	readOnly bool
	// pinnedManifest is non-empty for a session opened at a fixed historical
	// manifest ("Restore from…", prompts/054) rather than the source's latest
	// snapshot. Such a session is always readOnly, hydrates once from that
	// manifest and never changes again, so it skips rebaseToLatest and the
	// external-change poll entirely — there is nothing to fast-forward onto.
	pinnedManifest string
	// subpath is non-empty for a domain scoped to a subtree of source
	// (prompts/091) rather than the whole thing — set once at open, never
	// changes for the session's lifetime. source's own snapshot lineage is
	// unaffected: subpath only changes what this domain's store hydrates as
	// its own root and, at commit time, where its overlay gets spliced back
	// into the shared lineage's current tree (createsnapshot.go).
	subpath string
	deb     *debouncer
	emit    func(kind string, fields map[string]any)

	// prompts/191: the Manager's network state (nil: up, as in tests),
	// the commit backoff (nil: defaultRetryDelays), and whether this
	// offline period's snapshot.waiting was emitted.
	net            *netState
	retry          []time.Duration
	waitingOffline atomic.Bool
	// The progress watch of commit attempts (uploadwatch.go): the
	// Manager's average gap between blob writes (nil: ownPace), and the
	// knobs (nil: defaultWatchConfig; tests shrink them).
	pace     *uploadPace
	ownPace  *uploadPace
	paceOnce sync.Once
	watchCfg *watchConfig
	// muUpload guards the running attempt's cancel (snapshot.stop ends it),
	// its slow stretch, and the last upload.state emitted.
	muUpload        sync.Mutex
	attemptCancel   context.CancelCauseFunc
	slow            bool
	slowSince       time.Time
	lastUploadState string
	// muFailure orders the read-modify-writes of metaCommitFailure.
	muFailure sync.Mutex

	// prefetch is the prompts/018-prefetch-cache.md sparse-region read cache
	// (content.ensure). It is entirely separate from st: a read-cache bug
	// here can never affect the metadata/delta store's correctness.
	prefetch *prefetch.Cache

	// uploading is true while a snapshot push is in flight. Dirty items report
	// it as `uploading` so Finder can spin them (P2); it flips false again when
	// the push completes and the items go clean.
	uploading atomic.Bool

	// itemUpd holds the IDs of mutable-top items whose upload state changed
	// (dirty→uploading when a push starts, →clean when it completes) but which
	// the system has not been re-read for yet. The working-set change feed
	// (workingSetChanges) drains this and reports the items as didUpdate, so
	// Finder re-reads them and the "waiting to upload" badge / spinner tracks
	// reality. Without it, the .workingSet signal on snapshot.started/completed
	// reached an enumerateChanges that only diffed the .snapshots manifest set,
	// so the badge never cleared.
	muUpd   sync.Mutex
	itemUpd map[string]bool
	// itemDel holds IDs of mutable-top items that vanished upstream (a Rebase
	// forgot them because another client's snapshot removed them); the change
	// feed reports these as didDeleteItems.
	itemDel map[string]bool
	// fromRebase holds the pending IDs a rebase marked (prompts/162: W3
	// counts), guarded by muUpd.
	fromRebase map[string]bool
	// rebaseMarked counts the IDs rebases marked since the last feed reply
	// (guarded by muUpd).
	rebaseMarked int
	// muOwed orders noteOwed's writes of metaFeedOwed; owedLast is the
	// last value written.
	muOwed   sync.Mutex
	owedLast string
	// lostAtCrash is what the previous session still owed fileproviderd when
	// it died without a close (prompts/162), reported once by repo.open.
	lostAtCrash *FeedLoss

	// snapCtx scopes every snapshot upload to the session lifetime. A snapshot
	// can block on a stalled repo backend; cancelling this on close (after a
	// grace period) aborts a wedged upload so teardown always returns instead of
	// hanging forever (which previously left a zombie extension holding the
	// domain). Abandoning a slow quit-time flush is safe — dirty content is
	// durable in the delta area and re-snapshotted on the next open.
	snapCtx    context.Context
	snapCancel context.CancelFunc

	// gitAncestorCache memoizes, per live-tree directory item ID, whether that
	// directory (or one of its ancestors) is named ".git" — underGitLive
	// (ops.go), prompts/049-snapshots-spotlight-mitigation-cheap-tactics.md's
	// tactic 2 extended to the live tree. Guarded by its own mutex: unlike
	// writes/poll/rebase (serialized by the actor, debounce.go),
	// dir.enumerate/item.get can run concurrently across OS threads
	// (Extension.swift's concurrent DispatchQueue). Best-effort: a rename
	// that moves something into or out of a `.git` directory doesn't
	// invalidate already-cached entries, so a stale answer is possible after
	// such a rename — acceptable for a content-type *hint*, not a
	// correctness-sensitive value.
	muGitCache       sync.Mutex
	gitAncestorCache map[string]bool

	// muPackage orders a package's tree replacement (item.modify with
	// contents, replacePackageContents: write) against its materialization
	// (package.materialize: read). Replacement clears the children, imports
	// the bundle, and bumps the generation last, so a materialize running in
	// between returned a partial tree under the old pkg:<generation>
	// (prompts/149). One lock for every package of the session: packages are
	// rare and replacing one is quick.
	muPackage sync.RWMutex

	closeOnce sync.Once

	// hold leaves large items still being written out of debounce
	// snapshots (hold.go, prompts/181).
	hold holdState

	// inflight counts the requests running on the session (prompts/152).
	// withSession and Read add under Manager.mu while the session is
	// registered; every close path removes it from Manager.sessions under
	// Manager.mu first, so no Add follows close's Wait.
	inflight sync.WaitGroup
}

// inflightCloseGrace bounds how long close waits for running requests. One
// stuck past it (a stalled repository read) then meets a closed store, which
// answers store.ErrClosed: op-failed, never not-found. var for tests.
var inflightCloseGrace = 15 * time.Second

// lookupLive returns itemID's live record, or the error response: not-found
// only when the store has no such record or holds a tombstone. A closed
// store or a read error is op-failed, which Swift maps to the transient
// .serverUnreachable: fileproviderd reads not-found (.noSuchItem) as "the
// item is gone" and deletes its disk copy (prompts/152).
func (s *Session) lookupLive(itemID string) (store.Record, []byte) {
	rec, err := s.st.Lookup(itemID)

	switch {
	case errors.Is(err, store.ErrUnknownItem):
		return rec, errResponse(CodeNotFound, "no item %q", itemID)
	case err != nil:
		log.Printf("[%s] lookup %q: %v; answering op-failed, not not-found", tag, itemID, err)
		return rec, errResponse(CodeOpFailed, "looking up %q: %v", itemID, err)
	case rec.Tombstone:
		return rec, errResponse(CodeNotFound, "no item %q", itemID)
	}

	return rec, nil
}

// adopt builds repo.open's answer for prev, the open session at stateDir.
// The caller counted it in prev.inflight under m.mu; adopt releases that.
// It reports false when a close removed prev from the table meanwhile: the
// handle is gone, so the caller opens a new session (prompts/168).
func (m *Manager) adopt(ctx context.Context, prev *Session, prevHandle uint64, stateDir string) ([]byte, bool) {
	release := sync.OnceFunc(prev.inflight.Done)
	defer release()

	if adoptPauseHook != nil {
		adoptPauseHook()
	}

	pending := prev.hasPendingChanges()
	log.Printf("[%s] repo.open: adopting open session %d for %s (pendingChanges=%v)", tag, prevHandle, stateDir, pending)

	root, _ := prev.st.Get(store.RootID)

	rootItem, err := prev.itemFromRecordLive(ctx, root)

	m.mu.Lock()
	live := m.sessions[prevHandle] == prev
	m.mu.Unlock()

	if !live {
		// Let the close finish before the caller opens the same store:
		// closeOnce makes this wait for the closer's close (or run it).
		release()
		prev.close(ctx)

		return nil, false
	}

	if err != nil { // prompts/164 decision 21
		return errResponse(CodeOpFailed, "root item: %v", err), true
	}

	subpathMissing, commitsBlocked := prev.backingAnswer()

	return okResponse(map[string]any{
		"handle":       prevHandle,
		"root":         rootItem,
		"baseManifest": prev.st.GetMeta("baseManifest"),
		"readOnly":     prev.readOnly,
		"capsResync":   prev.capsResyncPending(),
		// prompts/160: changes the feed still owes fileproviderd,
		// whose events went to a Provider that has gone. Swift
		// signals the working set.
		"pendingChanges": pending,
		// prompts/188: backing state whose transition events may have
		// gone to no Provider. Swift sets the picker's flags from it.
		"subpathMissing": subpathMissing,
		"commitsBlocked": commitsBlocked,
		// prompts/191: the failing commit sequence once it gave up, else
		// null. Swift sets the app's warning from it.
		"commitFailing": prev.commitFailing(),
	}), true
}

// adoptPauseHook, when set (tests only), runs in repo.open's adopt path
// after the session is chosen and before its answer is built (prompts/168).
var adoptPauseHook func()

// enter returns handle's session counted as in flight, or false. Callers
// must call s.inflight.Done().
func (m *Manager) enter(handle uint64) (*Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	s, ok := m.sessions[handle]
	if ok {
		s.inflight.Add(1)
	}

	return s, ok
}

// waitInflight waits up to inflightCloseGrace for the requests running on s.
func (s *Session) waitInflight() {
	done := make(chan struct{})

	go func() {
		s.inflight.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(inflightCloseGrace):
		log.Printf("[%s] close: session %d still has requests running after %v; closing anyway (they answer op-failed)", tag, s.handle.Load(), inflightCloseGrace)
	}
}

// snapshotContext returns the session-scoped snapshot context, falling back to
// Background for sessions constructed without one (some unit tests).
func (s *Session) snapshotContext() context.Context {
	if s.snapCtx != nil {
		return s.snapCtx
	}

	return context.Background()
}

// markItemsChanged records item IDs to re-report through the working-set change
// feed the next time the system asks for changes.
func (s *Session) markItemsChanged(ids ...string) {
	if len(ids) == 0 {
		return
	}

	s.muUpd.Lock()

	if s.itemUpd == nil {
		s.itemUpd = map[string]bool{}
	}

	for _, id := range ids {
		s.itemUpd[id] = true
	}

	s.muUpd.Unlock()

	s.noteOwed() // prompts/162
}

// drainItemUpdates returns and clears the pending item-update set (sorted).
func (s *Session) drainItemUpdates() []string {
	s.muUpd.Lock()
	defer s.muUpd.Unlock()

	if len(s.itemUpd) == 0 {
		return nil
	}

	ids := make([]string, 0, len(s.itemUpd))
	for id := range s.itemUpd {
		ids = append(ids, id)
	}

	s.itemUpd = map[string]bool{}

	sort.Strings(ids)

	return ids
}

// markItemsRemoved records item IDs to report as deletions through the change
// feed (used by Rebase for items removed by another client's snapshot).
func (s *Session) markItemsRemoved(ids ...string) {
	if len(ids) == 0 {
		return
	}

	s.muUpd.Lock()

	if s.itemDel == nil {
		s.itemDel = map[string]bool{}
	}

	for _, id := range ids {
		s.itemDel[id] = true
		delete(s.itemUpd, id) // a removed item must not also be reported as updated
	}

	s.muUpd.Unlock()

	s.noteOwed() // prompts/162
}

// drainItemRemovals returns and clears the pending item-removal set (sorted).
func (s *Session) drainItemRemovals() []string {
	s.muUpd.Lock()
	defer s.muUpd.Unlock()

	if len(s.itemDel) == 0 {
		return nil
	}

	ids := make([]string, 0, len(s.itemDel))
	for id := range s.itemDel {
		ids = append(ids, id)
	}

	s.itemDel = map[string]bool{}

	sort.Strings(ids)

	return ids
}

// drainPendingPage takes at most n IDs from the pending sets (prompts/161):
// removals first, then updates, each in sorted order. What it doesn't take
// stays pending, so a close persists it (prompts/160) and the next feed
// reply carries it. left reports whether anything stays. n <= 0 takes all.
func (s *Session) drainPendingPage(n int) (upd, del []string, left bool) {
	s.muUpd.Lock()
	defer s.muUpd.Unlock()

	take := func(set map[string]bool) []string {
		if len(set) == 0 {
			return nil
		}

		ids := make([]string, 0, len(set))
		for id := range set {
			ids = append(ids, id)
		}

		sort.Strings(ids)

		if n > 0 {
			room := n - len(upd) - len(del)
			if room < len(ids) {
				ids = ids[:max(room, 0)]
			}
		}

		for _, id := range ids {
			delete(set, id)
		}

		return ids
	}

	del = take(s.itemDel)
	upd = take(s.itemUpd)

	return upd, del, len(s.itemUpd) > 0 || len(s.itemDel) > 0
}

// dirtyItemIDs lists the mutable-top items that currently change the base
// snapshot and carry a Finder badge (created/modified/moved), excluding
// tombstones (already gone from Finder). Captured before a push so the same
// items can be re-reported as clean when it completes.
func (s *Session) dirtyItemIDs() []string {
	return s.dirtyItemIDsExcept(nil)
}

// dirtyItemIDsExcept is dirtyItemIDs without the IDs in except.
func (s *Session) dirtyItemIDsExcept(except map[string]bool) []string {
	var ids []string

	for _, rec := range s.st.ModifiedRecords() {
		if !rec.Tombstone && !except[rec.ID] {
			ids = append(ids, rec.ID)
		}
	}

	return ids
}

// markUploading tags a dirty item as actively uploading when a snapshot push is
// in flight, so Swift maps it to NSFileProviderItem.isUploading (P2 spinner).
func (s *Session) markUploading(it Item) Item {
	if it.Dirty && s.uploading.Load() {
		it.Uploading = true
	}

	return it
}

// Manager owns the handle registry and dispatch. One process-wide instance
// backs the C ABI.
type Manager struct {
	mu       sync.Mutex
	next     uint64
	sessions map[uint64]*Session
	// byStateDir maps an open session's stateDir to its handle (see
	// Session.openKey).
	byStateDir map[string]uint64
	requests   map[string]context.CancelFunc
	sink       func(eventJSON string)

	// net is the network state the KopiaWriter reports (net.state,
	// prompts/191); every session points at it.
	net netState
	// pace is the running average of the time between completed blob
	// writes of commits (uploadwatch.go); every session points at it.
	pace uploadPace

	// The idle-close reaper (lifecycle.go), started by the first repo.detach.
	reaperOnce sync.Once
	stopOnce   sync.Once
	reaperStop chan struct{}

	dispatchRec  *stats.Recorder
	dispatchMu   sync.Mutex
	dispatchLast map[string]time.Time
	dispatchGaps map[string][]float64
}

// dispatchFlushThreshold is how many inter-arrival gaps accumulate for one op
// kind before a DispatchEvent summarizing them is logged and the buffer
// resets (prompts/090-attribution-logging-fileproviderd-vs-kopiabrowser-latency.md).
const dispatchFlushThreshold = 500

// NewManager creates an empty Manager.
func NewManager() *Manager {
	return &Manager{
		sessions:     map[uint64]*Session{},
		byStateDir:   map[string]uint64{},
		requests:     map[string]context.CancelFunc{},
		reaperStop:   make(chan struct{}),
		dispatchRec:  stats.New(),
		dispatchLast: map[string]time.Time{},
		dispatchGaps: map[string][]float64{},
	}
}

// recordDispatch tracks the inter-arrival gap for op — the time since the
// previous dispatch of that same op kind into Call — and flushes a
// DispatchEvent summary once dispatchFlushThreshold gaps have accumulated.
// The very first dispatch of an op kind has no prior arrival to diff against
// and is only recorded as the new "last" timestamp.
func (m *Manager) recordDispatch(op string) {
	now := time.Now()

	m.dispatchMu.Lock()
	defer m.dispatchMu.Unlock()

	if last, ok := m.dispatchLast[op]; ok {
		m.dispatchGaps[op] = append(m.dispatchGaps[op], float64(now.Sub(last).Microseconds())/1000)
	}

	m.dispatchLast[op] = now

	if len(m.dispatchGaps[op]) >= dispatchFlushThreshold {
		m.flushDispatchLocked(op)
	}
}

// flushDispatchLocked summarizes and clears the accumulated inter-arrival
// gaps for op. Caller holds dispatchMu.
func (m *Manager) flushDispatchLocked(op string) {
	gaps := m.dispatchGaps[op]
	m.dispatchGaps[op] = nil

	if len(gaps) == 0 {
		return
	}

	sort.Float64s(gaps)

	n := len(gaps)
	p99 := gaps[int(float64(n-1)*0.99)]

	m.dispatchRec.Record(stats.DispatchEvent{
		Op:    op,
		Count: n,
		MinMs: int64(gaps[0]),
		P50Ms: int64(gaps[n/2]),
		P99Ms: int64(p99),
		MaxMs: int64(gaps[n-1]),
	})
}

// SetEventSink installs the Go→Swift event emitter (kfp_set_event_callback).
func (m *Manager) SetEventSink(sink func(eventJSON string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sink = sink
}

func (m *Manager) emit(kind string, fields map[string]any) {
	m.mu.Lock()
	sink := m.sink
	m.mu.Unlock()

	if sink == nil {
		return
	}

	line := map[string]any{"kind": kind, "time": time.Now().UTC().Format(time.RFC3339Nano)}
	for k, v := range fields {
		line[k] = v
	}

	data, err := json.Marshal(line)
	if err != nil {
		return
	}

	sink(string(data))
}

func (m *Manager) session(handle uint64) (*Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	s, ok := m.sessions[handle]

	return s, ok
}

// request is the kfp_call envelope.
type request struct {
	Op        string          `json:"op"`
	RequestID string          `json:"requestId,omitempty"`
	Handle    uint64          `json:"handle,omitempty"`
	Args      json.RawMessage `json:"args,omitempty"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func errResponse(code, format string, args ...any) []byte {
	data, _ := json.Marshal(map[string]errorBody{ //nolint:errcheck
		"error": {Code: code, Message: fmt.Sprintf(format, args...)},
	})

	return data
}

func okResponse(result any) []byte {
	data, err := json.Marshal(map[string]any{"result": result})
	if err != nil {
		return errResponse(CodeOpFailed, "encoding result: %v", err)
	}

	return data
}

// tag prefixes this package's diagnostic log lines ("[session] …"). The lines
// go to the standard logger, which kfp_set_log_path redirects to the durable
// app-group log file (readable via tools/diagnose.sh); before any redirect they
// go to the process stderr. Tests capture them via log.SetOutput. SECURITY:
// never pass a repository password or connection token to a log call.
const tag = "session"

// metaLastGracefulCloseAt is a store meta key (RFC3339Nano timestamp) set by
// Session.close and consumed once by the next opRepoOpen
// (prompts/090-attribution-logging-fileproviderd-vs-kopiabrowser-latency.md):
// turns prompts/087's indirect, unified-log PID-scraping relaunch detection
// into a direct signal the extension logs about itself. Present and parseable
// on open ⇒ the previous session for this domain's store ended gracefully;
// absent (including the very first open ever) ⇒ either a first open or the
// previous session never reached close() — a crash, not normal recycling.
const metaLastGracefulCloseAt = "lastGracefulCloseAt"

// Call dispatches one kfp_call request and always returns a JSON response.
//
// Call is invoked concurrently: kfp_call (ffi.go) is a //export'd C symbol
// calling into this same *Manager, and fileproviderd/Swift can call it from
// several native threads at once — different domains running in parallel,
// and, within one domain, a request.cancel racing the very op it targets
// (prompts/design.md §3-Q2). There is no goroutine boundary in this package that
// serializes calls, so Manager-level state Call touches must be safe for
// that concurrent entry (m.mu guards sessions/requests/sink). Per-Session
// state is not independently synchronized here; it relies on fileproviderd
// serializing the calls it makes against any one domain/handle.
func (m *Manager) Call(requestJSON []byte) []byte {
	var req request
	if err := json.Unmarshal(requestJSON, &req); err != nil {
		return errResponse(CodeInvalidRequest, "decoding request: %v", err)
	}

	m.recordDispatch(req.Op)

	ctx := context.Background()

	if req.RequestID != "" {
		var cancel context.CancelFunc

		ctx, cancel = context.WithCancel(ctx)

		m.mu.Lock()
		m.requests[req.RequestID] = cancel
		m.mu.Unlock()

		defer func() {
			m.mu.Lock()
			delete(m.requests, req.RequestID)
			m.mu.Unlock()
			cancel()
		}()
	}

	switch req.Op {
	case "repo.connect":
		return m.opRepoConnect(ctx, req.Args)
	case "repo.validate":
		return m.opRepoValidate(ctx, req.Args)
	case "repo.sources":
		return m.opRepoSources(ctx, req.Args)
	case "source.listDir":
		return m.opSourceListDir(ctx, req.Args)
	case "repo.open":
		return m.opRepoOpen(ctx, req.Args)
	case "repo.close":
		return m.opRepoClose(ctx, req.Handle)
	case "repo.detach":
		return m.opRepoDetach(req.Handle)
	case "repo.closeDomain":
		return m.opRepoCloseDomain(ctx, req.Args)
	case "net.state":
		return m.opNetState(req.Args)
	case "snapshot.list":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opSnapshotList(ctx, req.Args) })
	case "snapshot.latest":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opSnapshotLatest(ctx, req.Args) })
	case "snapshot.create":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opSnapshotCreate(ctx, m, req.Args) })
	case "snapshot.stop":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opSnapshotStop() })
	case "item.get":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opItemGet(ctx, req.Args) })
	case "content.ensure":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opContentEnsure(ctx, req.Args) })
	case "dir.enumerate":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opDirEnumerate(ctx, req.Args) })
	case "hierarchy.evictable":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opHierarchyEvictable(req.Args) })
	case "debug.subtree":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opDebugSubtree(ctx, req.Args) })
	case "prefetch.evict":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opPrefetchEvict(req.Args) })
	case "package.materialize":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opPackageMaterialize(ctx, req.Args) })
	case "item.create":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opItemCreate(ctx, req.Args) })
	case "item.modify":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opItemModify(ctx, req.Args) })
	case "item.delete":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opItemDelete(req.Args) })
	case "history.putback.resolve":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opPutBackResolve(req.Args) })
	case "history.putback.accept":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opPutBackAccept(ctx, req.Args) })
	case "stats.get":
		// Placeholder pending the app-UI stats dashboard (design §9.1): the
		// per-kind aggregation is unbuilt and will be reworked when that UI
		// lands, so the op currently reports no aggregates. The ABI stays put.
		return m.withSession(req.Handle, func(s *Session) []byte { return okResponse(map[string]any{"aggregates": map[string]any{}}) })
	case "request.cancel":
		return m.opRequestCancel(req.Args)
	case "repo.poll":
		return m.withSession(req.Handle, func(s *Session) []byte { return s.opRepoPoll(ctx) })
	case "workingset.anchor":
		return m.withSession(req.Handle, func(s *Session) []byte {
			return okResponse(map[string]any{"anchor": s.workingSetAnchor()})
		})
	case "workingset.baseline":
		return m.withSession(req.Handle, func(s *Session) []byte {
			return okResponse(map[string]any{"items": s.workingSetBaseline()})
		})
	case "workingset.changes":
		return m.withSession(req.Handle, func(s *Session) []byte {
			var a workingSetChangesArgs
			if len(req.Args) > 0 && string(req.Args) != "null" {
				if err := json.Unmarshal(req.Args, &a); err != nil {
					return errResponse(CodeInvalidRequest, "workingset.changes args: %v", err)
				}
			}
			ch, err := s.workingSetChangesFrom(ctx, a.BatchSize, a.From)
			if err != nil {
				return errResponse(CodeOpFailed, "working set changes: %v", err)
			}
			return okResponse(ch)
		})
	case "changes.since":
		return errResponse(CodeUnimplemented, "op %q arrives with the working-set change feed (prompts/design.md P6+)", req.Op)
	default:
		return errResponse(CodeUnknownOp, "unknown op %q", req.Op)
	}
}

func (m *Manager) withSession(handle uint64, fn func(*Session) []byte) []byte {
	s, ok := m.enter(handle)
	if !ok {
		return errResponse(CodeBadHandle, "no session with handle %d", handle)
	}
	defer s.inflight.Done()

	return fn(s)
}

func (m *Manager) opRequestCancel(args json.RawMessage) []byte {
	var a struct {
		RequestID string `json:"requestId"`
	}

	if err := json.Unmarshal(args, &a); err != nil || a.RequestID == "" {
		return errResponse(CodeInvalidRequest, "request.cancel needs requestId")
	}

	m.mu.Lock()
	cancel, ok := m.requests[a.RequestID]
	m.mu.Unlock()

	if ok {
		cancel()
	}

	return okResponse(map[string]any{"canceled": ok})
}

// Read backs kfp_read: fill buf from the item's content at offset. Dirty
// items read from the delta area; clean items stream from the repository.
// Returns bytes read (0 = EOF) or a negative ReadErr code. Every call logs a
// `fetch` stats event (§9.1) — this is what lets the runbook verify that a
// preview of a large asset stayed ranged instead of materializing it.
func (m *Manager) Read(handle uint64, itemID string, offset int64, buf []byte) int64 {
	s, ok := m.enter(handle)
	if !ok {
		return ReadErrBadHandle
	}
	defer s.inflight.Done()

	if _, ok := isNeverIndexSentinelID(itemID); ok {
		return 0 // synthetic zero-byte sentinel, live `.git` directory
	}

	rec, err := s.st.Lookup(itemID)
	if err != nil && !errors.Is(err, store.ErrUnknownItem) {
		return ReadErrIO // closed or unreadable, not missing (prompts/152)
	}

	if err != nil || rec.Tombstone {
		return ReadErrNotFound
	}

	if rec.Type != string(snapshot.EntryTypeFile) {
		return ReadErrNotFile
	}

	start := time.Now()
	n := s.readContent(&rec, offset, buf)

	// True content size: for a clean file it lives in the base DirEntry, not
	// rec.Size (which is only set once the file is dirtied).
	fullSize := rec.Size
	if !rec.Dirty && rec.Base != nil {
		if de, err := gokopiafp.DecodeDirEntry(rec.Base); err == nil {
			fullSize = de.FileSize
		}
	}

	s.rec.Record(stats.FetchEvent{
		Item:   itemID,
		Offset: offset,
		Bytes:  max(n, 0),
		Err:    min(n, 0),
		Ranged: offset != 0 || n < fullSize,
		Ms:     time.Since(start).Milliseconds(),
	})

	return n
}

func (s *Session) readContent(rec *store.Record, offset int64, buf []byte) int64 {
	if rec.Dirty {
		f, err := os.Open(s.st.ContentPath(rec))
		if err != nil {
			return ReadErrIO
		}
		defer f.Close() //nolint:errcheck

		n, err := f.ReadAt(buf, offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return ReadErrIO
		}

		return int64(n) // short count or 0 signals EOF, matching repo reads
	}

	if rec.Base == nil {
		return ReadErrInternal
	}

	var n int

	err := s.readRetryingMissingBlob(context.Background(), "read", rec.ID, func() error {
		var rerr error
		n, rerr = s.repo.ReadFile(context.Background(), rec.Base, offset, buf)

		return rerr
	})
	if err != nil {
		if isContentGone(err) {
			log.Printf("[%s] read: content gone from the repository: item=%s: %v", tag, rec.ID, err)
			return ReadErrGone
		}

		return ReadErrIO
	}

	return int64(n)
}

// Close closes every open session (process shutdown). Each close persists
// the session's pending working-set changes (prompts/160).
func (m *Manager) Close() {
	m.stopOnce.Do(func() { close(m.reaperStop) })

	m.mu.Lock()
	handles := make([]uint64, 0, len(m.sessions))

	for h := range m.sessions {
		handles = append(handles, h)
	}
	m.mu.Unlock()

	for _, h := range handles {
		m.opRepoClose(context.Background(), h)
	}
}

const storeSubdir = "store"

func (m *Manager) opRepoOpen(ctx context.Context, args json.RawMessage) []byte {
	var a struct {
		repoSource
		Password string `json:"password"`
		Source   string `json:"source"`
		StateDir string `json:"stateDir"`
		ReadOnly bool   `json:"readOnly,omitempty"`
		// ManifestID pins the session to one historical manifest ("Restore
		// from…", prompts/054) instead of the source's latest snapshot.
		ManifestID string `json:"manifestID,omitempty"`
		// Subpath scopes this domain to a subtree of source (prompts/091)
		// instead of the whole thing — a plain relative path, no leading
		// slash. Empty means "full source," matching every domain today.
		Subpath string `json:"subpath,omitempty"`
	}

	if err := json.Unmarshal(args, &a); err != nil {
		return errResponse(CodeInvalidRequest, "decoding repo.open args: %v", err)
	}

	if !a.present() || a.Source == "" || a.StateDir == "" {
		return errResponse(CodeInvalidRequest, "repo.open needs configPath or config, source, stateDir")
	}

	// Pinning to a fixed manifest and allowing writes makes no sense: the
	// whole point of a pinned view is that it never changes.
	if a.ManifestID != "" && !a.ReadOnly {
		return errResponse(CodeInvalidRequest, "manifestID requires readOnly")
	}

	openKey := fmt.Sprintf("%s|%s|%v|%s", a.Source, a.Subpath, a.ReadOnly, a.ManifestID)

	// One process (the KopiaWriter) may outlive the Provider that opened a
	// session; when that domain's Provider comes back and opens again, hand
	// it the live session. A changed domain configuration closes the old one.
	m.mu.Lock()
	prevHandle, havePrev := m.byStateDir[a.StateDir]
	prev := m.sessions[prevHandle]
	adopting := havePrev && prev != nil && prev.openKey == openKey

	// Attach under m.mu, so the idle close (reapIdle) can't take a session
	// a Provider is adopting (prompts/156). Count the adopt as in flight
	// while the session is still registered, so a close (repo.closeDomain)
	// waits for it before closing the store (prompts/168).
	if adopting {
		prev.detachedAt = time.Time{}
		prev.inflight.Add(1)
	}
	m.mu.Unlock()

	if adopting {
		if res, ok := m.adopt(ctx, prev, prevHandle, a.StateDir); ok {
			return res
		}
		// A close took the session while the answer was built: open afresh.
		log.Printf("[%s] repo.open: session %d for %s was closed while being adopted; opening a new one", tag, prevHandle, a.StateDir)
	} else if havePrev && prev != nil {
		log.Printf("[%s] repo.open: %s reopened with a different configuration; closing session %d", tag, a.StateDir, prevHandle)
		m.opRepoClose(ctx, prevHandle)
	}

	// Events log through the standard logger (durable app-group file via
	// kfp_set_log_path); the Recorder owns no file, so there is nothing to close.
	rec := stats.New()

	r, err := a.open(ctx, a.Password)
	if err != nil {
		return errResponse(openErrorCode(err), "opening repository: %v", err)
	}

	st, err := store.Open(filepath.Join(a.StateDir, storeSubdir), rec)
	if err != nil {
		r.Close(ctx) //nolint:errcheck
		return errResponse(CodeOpFailed, "opening store: %v", err)
	}

	graceful := logColdStart(st)

	// prompts/091: persisted alongside baseManifest so CreateSnapshot
	// (createsnapshot.go), which receives only *store.Store and has no
	// access to this Session, can tell a subpath-scoped domain apart from a
	// full-source one at commit time. Set unconditionally on every open
	// (not just first hydrate) since it's cheap and keeps the store's
	// on-disk value in sync with whatever this open actually requested.
	st.SetMeta("subpath", a.Subpath)

	// A previous run may have left a snapshot staging dir (hard links pinning
	// frozen content) if it was killed mid-upload; no snapshot is running at
	// open, so any staging is stale — reclaim it.
	if serr := gokopiafp.SweepStaging(st); serr != nil {
		log.Printf("[%s] repo.open: sweeping stale staging: %v", tag, serr)
	}

	// Own bbolt db (not a store.bbolt bucket) under the same store dir, so
	// its lifecycle is isolated from the store's overlay/drain machinery but
	// still lives under the per-domain directory domain removal already
	// wipes (prompts/018-prefetch-cache.md).
	pf, err := prefetch.Open(filepath.Join(a.StateDir, storeSubdir, "prefetch"),
		prefetch.DefaultWindow, prefetch.DefaultMaxFiles, prefetch.DefaultMaxConcurrentGrowth, rec)
	if err != nil {
		st.Close()   //nolint:errcheck
		r.Close(ctx) //nolint:errcheck
		return errResponse(CodeOpFailed, "opening prefetch cache: %v", err)
	}

	s := &Session{repo: r, st: st, rec: rec, source: a.Source, readOnly: a.ReadOnly, pinnedManifest: a.ManifestID, subpath: a.Subpath, prefetch: pf}
	s.stateDir, s.openKey = a.StateDir, openKey
	s.net = &m.net
	s.pace = &m.pace
	s.baseUploadState()
	s.emit = func(kind string, fields map[string]any) {
		f := make(map[string]any, len(fields)+1)
		for k, v := range fields {
			f[k] = v
		}

		f["handle"] = s.handle.Load()
		m.emit(kind, f)
	}
	s.snapCtx, s.snapCancel = context.WithCancel(context.Background())
	s.deb = newDebouncer(defaultQuietPeriod, defaultMaxLatency, s.doSnapshot)

	// first open of this domain: hydrate the store from the pinned manifest
	// (prompts/054) or, ordinarily, the source's latest snapshot.
	if _, ok := st.Get(store.RootID); !ok {
		var (
			info gokopiafp.ManifestInfo
			ierr error
		)

		if a.ManifestID != "" {
			info, ierr = r.LoadManifestInfo(ctx, a.ManifestID)
		} else {
			info, ierr = r.LatestSnapshot(ctx, a.Source)
		}

		if ierr != nil {
			s.close(ctx)

			if isBackingGone(ierr) {
				log.Printf("[%s] repo.open: backing missing: source=%q manifest=%q: %v", tag, a.Source, a.ManifestID, ierr)
				return errResponse(CodeBackingGone, "no snapshot to hydrate from: %v", ierr)
			}

			return errResponse(CodeOpFailed, "no snapshot to hydrate from: %v", ierr)
		}

		rootEntry := info.RootEntry

		// prompts/091: a subpath-scoped domain hydrates its store root from
		// the subtree at Subpath within the resolved manifest's root, not
		// the manifest's own root — the domain's local view (enumeration,
		// put-back path walks) is then rooted exactly as if Subpath were
		// its own top-level source, same as every full-source domain
		// today. The manifest's true root — and source's single shared
		// lineage — is untouched by this; only this domain's own local
		// hydration point differs.
		if a.Subpath != "" {
			descended, derr := r.DescendPath(ctx, info.RootEntry, a.Subpath)
			if derr != nil {
				s.close(ctx)
				return errResponse(CodeOpFailed, "resolving subpath %q: %v", a.Subpath, derr)
			}

			rootEntry = descended
		}

		if herr := st.Hydrate(rootEntry, rootFallbackName(a.Source, a.Subpath), info.ID, info.StartTime); herr != nil {
			s.close(ctx)
			return errResponse(CodeOpFailed, "hydrating store: %v", herr)
		}

		// Nothing was reported yet: no capabilities to correct (prompts/135).
		st.SetMeta(metaCapsMode, capsModeOf(a.ReadOnly))
	} else if a.ManifestID != "" {
		s.checkPinnedBacking(ctx)
	}

	// prompts/160: the working-set changes the previous session owed
	// fileproviderd when it closed.
	s.checkFeedLostAtOpen(graceful) // prompts/162, before the reload marks
	s.loadPendingChanges()

	// Recover a debounce lost to an earlier shutdown: if the store still holds
	// un-snapshotted edits, arm the timer so they get captured (design Q7).
	// Excludes records that have been failing commit ("not found among
	// siblings") for longer than gokopiafp.StuckRecordThreshold
	// (prompts/088-permanently-stuck-dirty-items-produce-chains-of-identical-snapshots.md)
	// — otherwise a permanently-stuck record re-arms the debounce on every
	// one of prompts/087's ~90s relaunches for content that never actually
	// lands. Manual/shutdown-triggered snapshots still pick stuck records up
	// via the unfiltered DirtyCount/ModifiedRecords used elsewhere.
	if !a.ReadOnly && st.DirtyCountExcludingStuck(gokopiafp.StuckRecordThreshold, time.Now()) > 0 {
		s.deb.schedule()
	}

	root, _ := st.Get(store.RootID)

	rootItem, err := s.itemFromRecordLive(ctx, root)
	if err != nil { // a symlink root whose target can't be read (prompts/164 decision 21)
		s.close(ctx)
		return errResponse(CodeOpFailed, "root item: %v", err)
	}

	m.mu.Lock()
	m.next++
	handle := m.next
	m.sessions[handle] = s
	m.byStateDir[a.StateDir] = handle
	s.handle.Store(handle)
	m.mu.Unlock()

	// After registering: a net.state from here on reaches it too.
	s.applyNet()

	subpathMissing, commitsBlocked := s.backingAnswer()

	return okResponse(map[string]any{
		"handle":       handle,
		"root":         rootItem,
		"baseManifest": st.GetMeta("baseManifest"),
		"readOnly":     a.ReadOnly,
		// prompts/135: fileproviderd may hold the other mode's capabilities;
		// Swift signals the working set, whose feed re-reports every item.
		"capsResync": s.capsResyncPending(),
		// prompts/160: Swift signals the working set to deliver them.
		"pendingChanges": s.hasPendingChanges(),
		// prompts/162: what the previous session owed fileproviderd when it
		// died without a close (lost). Swift logs it; measurement only.
		"feedLostAtCrash": s.lostAtCrash,
		// prompts/188: the Provider sets the picker's flags from these.
		"subpathMissing": subpathMissing,
		"commitsBlocked": commitsBlocked,
		// prompts/191: as in adopt.
		"commitFailing": s.commitFailing(),
	})
}

// rootFallbackName is the name to give the store root when its manifest's
// root DirEntry has none (prompts/105): the basename of subpath for a
// subpath domain, else of source's path, which is what the kopia uploader
// itself writes as a root's name. Empty when neither yields a usable name;
// Store.Hydrate then falls back further.
func rootFallbackName(source, subpath string) string {
	p := subpath
	if p == "" && source != "" { // ParseSourceInfo("") resolves the cwd
		si, err := snapshot.ParseSourceInfo(source, "", "")
		if err != nil {
			return ""
		}

		p = si.Path
	}

	switch b := filepath.Base(filepath.ToSlash(p)); b {
	case ".", "/", "":
		return ""
	default:
		return b
	}
}

// openErrorCode classifies a repo-open failure so the extension can present
// an actionable message (design P8: wrong password, repo missing, backend
// unreachable such as Storj offline).
// repoSource says where an op's repository connection parameters come from:
// a kopia config file (ConfigPath — tests, CLI tools, legacy) or an in-memory
// LocalConfig (Config — `storage` + `caching`, prompts/096) so that storage
// credentials never touch disk. Config wins when both are present. It is
// embedded in each op's args, so both keys stay flat in the request JSON.
type repoSource struct {
	ConfigPath string          `json:"configPath,omitempty"`
	Config     json.RawMessage `json:"config,omitempty"`
}

func (s repoSource) present() bool { return s.ConfigPath != "" || len(s.Config) > 0 }

// describe is safe to log: it never includes the in-memory config, which holds
// credentials.
func (s repoSource) describe() string {
	if len(s.Config) > 0 {
		return "in-memory config"
	}

	return fmt.Sprintf("config file %q", s.ConfigPath)
}

func (s repoSource) open(ctx context.Context, password string) (*gokopiafp.Repo, error) {
	if len(s.Config) == 0 {
		return gokopiafp.OpenRepository(ctx, s.ConfigPath, password)
	}

	var lc repo.LocalConfig
	if err := json.Unmarshal(s.Config, &lc); err != nil {
		// the error text may quote config fragments; keep it generic.
		return nil, errors.New("decoding in-memory config")
	}

	return gokopiafp.OpenRepositoryFromConfig(ctx, &lc, password)
}

func openErrorCode(err error) string {
	switch {
	case errors.Is(err, repo.ErrInvalidPassword):
		return CodeBadPassword
	case errors.Is(err, repo.ErrRepositoryNotInitialized) || errors.Is(err, os.ErrNotExist):
		return CodeRepoNotFound
	case isUnreachable(err):
		return CodeUnreachable
	default:
		return CodeOpFailed
	}
}

// isUnreachable heuristically detects a backend the client couldn't reach
// (network/DNS/timeout), e.g. a Storj repository while offline.
func isUnreachable(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, s := range []string{"no such host", "connection refused", "timeout", "timed out",
		"network is unreachable", "dial tcp", "i/o timeout", "temporary failure in name resolution"} {
		if strings.Contains(msg, s) {
			return true
		}
	}

	return false
}

// snapshotCloseGrace bounds how long close() waits for the debounce flush (and
// any in-flight upload) before cancelling the snapshot context to force teardown
// to return. Long enough for a healthy flush, short enough that a stalled
// backend can't wedge the extension.
const snapshotCloseGrace = 15 * time.Second

func (s *Session) close(ctx context.Context) {
	// A second close would write meta to the closed store, whose Flush then
	// waits forever for a drain that has stopped (prompts/152).
	s.closeOnce.Do(func() { s.closeNow(ctx) })
}

func (s *Session) closeNow(ctx context.Context) {
	// Requests already running finish against an open store first
	// (prompts/152).
	s.waitInflight()

	s.stopHoldWake()

	if s.deb != nil {
		// A held item (hold.go) must not stay only local: the shutdown
		// flush holds nothing, but only runs for a burst the debouncer
		// hasn't fired yet, and a debounce run that held everything left
		// none.
		if s.hasHolds() {
			s.deb.schedule()
		}

		// flushAndClose snapshots any pending edits and waits for a running
		// upload (Q7). Bound that wait: if it exceeds the grace, cancel the
		// snapshot context so a wedged upload aborts and close() returns.
		if s.snapCancel != nil {
			grace := time.AfterFunc(snapshotCloseGrace, s.snapCancel)
			s.deb.flushAndClose()
			grace.Stop()
		} else {
			s.deb.flushAndClose()
		}
	}

	if s.snapCancel != nil {
		s.snapCancel()
	}

	if s.prefetch != nil {
		s.prefetch.Close() //nolint:errcheck
	}

	// Mark this as a graceful close before st.Close() releases the bbolt file
	// lock, so the next opRepoOpen against this same store can tell a normal
	// shutdown apart from a crash (metaLastGracefulCloseAt's doc comment).
	// In the same drain batch: the working-set changes still owed to
	// fileproviderd, including the clean transitions the flush above just
	// marked (prompts/160). The next open reloads them.
	s.st.SetMetas(map[string]string{
		metaLastGracefulCloseAt: time.Now().UTC().Format(time.RFC3339Nano),
		metaPendingWorkingSet:   s.pendingChangesToPersist(),
		metaFeedOwed:            "", // persisted above instead (prompts/162)
	})

	s.st.Close()      //nolint:errcheck
	s.repo.Close(ctx) //nolint:errcheck
}

// logColdStart reports, once per open, whether the previous session against
// st ended gracefully or not (metaLastGracefulCloseAt's doc comment) — a
// direct replacement for prompts/087's indirect unified-log PID-scraping
// technique. The marker is cleared immediately after being read so that if
// *this* session crashes before its own close(), the next open correctly
// reports graceful=false rather than replaying a stale timestamp.
func logColdStart(st *store.Store) (graceful bool) {
	last := st.GetMeta(metaLastGracefulCloseAt)
	if last == "" {
		log.Printf("[%s] cold start: graceful=false (no prior graceful-close marker found — first open, or the previous session did not close cleanly)", tag)
		return false
	}

	st.SetMeta(metaLastGracefulCloseAt, "")

	t, err := time.Parse(time.RFC3339Nano, last)
	if err != nil {
		log.Printf("[%s] cold start: graceful=true, but its timestamp %q failed to parse: %v", tag, last, err)
		return true
	}

	log.Printf("[%s] cold start: graceful=true sinceLastShutdown=%.1fs", tag, time.Since(t).Seconds())

	return true
}

func (m *Manager) opRepoClose(ctx context.Context, handle uint64) []byte {
	m.mu.Lock()
	s, ok := m.sessions[handle]
	delete(m.sessions, handle)

	if ok && m.byStateDir[s.stateDir] == handle {
		delete(m.byStateDir, s.stateDir)
	}
	m.mu.Unlock()

	if !ok {
		return errResponse(CodeBadHandle, "no session with handle %d", handle)
	}

	s.close(ctx)

	return okResponse(map[string]any{})
}
