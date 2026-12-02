package endpoint

import (
	"context"
	"hash/fnv"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/sync/semaphore"

	"ffuuzz/internal/metrics"
)

// Merger is the interface that the DB layer implements for recording merge
// operations triggered by endpoint pattern collapses.
type Merger interface {
	CatalogueReader
	// MergeRecordings updates target_path for all recordings whose target_path
	// starts with one of the given source prefixes, replacing the collapsed
	// segment with {_}. It preserves recordings referenced by campaigns or findings.
	// Returns the number of recordings updated.
	MergeRecordings(ctx context.Context, origin Origin, sourcePrefixes []string, targetPrefix string) (int, error)
}

// mergeTimeout is the maximum time allowed for a single merge operation.
const mergeTimeout = 60 * time.Second

// Fixed shards bound database work and preserve merge order within each origin.
const mergeWorkers = 4
const mergeQueueSize = 16
const captureWriters = 8

// This optional catalogue index must remain bounded even when capture storage rejects writes.
const maxResolverOrigins = 1024
const maxResolverNodes = 65536
const maxResolverSegments = 128

type mergeJob struct {
	origin  Origin
	sources []string
	target  string
}

type mergeQueue struct {
	jobs    chan mergeJob
	slots   chan struct{}
	writers *semaphore.Weighted
}

// Resolver manages per-origin segment tries and detects when observed paths
// should be collapsed into parameterised endpoint patterns. When a collapse is
// detected the Resolver rewrites affected DB recordings asynchronously.
type Resolver struct {
	mu     sync.Mutex
	tries  map[Origin]*trieNode
	nodes  int
	merger Merger
	logger zerolog.Logger
	ctx    context.Context
	cancel context.CancelFunc
	queues [mergeWorkers]mergeQueue
	done   chan struct{}
}

// NewResolver creates a Resolver that will use the given Merger for DB
// operations. The tries are empty; call RebuildFromDB to populate them.
func NewResolver(merger Merger, logger zerolog.Logger) *Resolver {
	ctx, cancel := context.WithCancel(context.Background())
	r := &Resolver{
		tries:  make(map[Origin]*trieNode),
		merger: merger,
		logger: logger.With().Str("component", "endpoint.resolver").Logger(),
		ctx:    ctx, cancel: cancel, done: make(chan struct{}),
	}
	// Each shard admits one active merge and a bounded number of waiting merges.
	var workers sync.WaitGroup
	for i := range r.queues {
		r.queues[i] = mergeQueue{
			jobs:    make(chan mergeJob, mergeQueueSize),
			slots:   make(chan struct{}, mergeQueueSize+1),
			writers: semaphore.NewWeighted(captureWriters),
		}
		workers.Add(1)
		go func(q *mergeQueue) {
			defer workers.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case job := <-q.jobs:
					if ctx.Err() == nil && q.writers.Acquire(ctx, captureWriters) == nil {
						r.executeMerge(job.origin, job.sources, job.target)
						q.writers.Release(captureWriters)
					}
					<-q.slots
				}
			}
		}(&r.queues[i])
	}
	go func() { workers.Wait(); close(r.done) }()
	return r
}

// Close cancels accepted merges and waits before the database is closed.
func (r *Resolver) Close(ctx context.Context) error {
	r.cancel()
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Routing all work for one origin to the same worker prevents reordering.
func (r *Resolver) queue(origin Origin) *mergeQueue {
	h := fnv.New32a()
	_, _ = h.Write([]byte(origin.Scheme + "://" + origin.Host))
	return &r.queues[h.Sum32()%mergeWorkers]
}

// ObservePath records a (already heuristically-normalised) path for the given
// origin. If the observation triggers a statistical collapse, the Resolver
// fires an async merge and returns the (possibly rewritten) pattern path.
func (r *Resolver) ObservePath(origin Origin, normalizedPath string) string {
	return r.ObservePathContext(r.ctx, origin, normalizedPath)
}

// Queue admission belongs to the capture deadline; accepted SQL work belongs to the resolver.
func (r *Resolver) ObservePathContext(ctx context.Context, origin Origin, normalizedPath string) string {
	return r.observePathContext(ctx, origin, normalizedPath, false)
}

// RecordPath coordinates committed captures with ordered, bounded merge work.
func (r *Resolver) RecordPath(ctx context.Context, origin Origin, path string, persist func(string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q := r.queue(origin)
	// Reserve before taking the reader barrier, so enqueue cannot block a merger.
	select {
	case q.slots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-r.ctx.Done():
		return persist(r.capturePath(origin, path))
	}
	reserved := true
	defer func() {
		if reserved {
			<-q.slots
		}
	}()
	if err := q.writers.Acquire(ctx, 1); err != nil {
		return err
	}
	defer q.writers.Release(1)
	if err := ctx.Err(); err != nil {
		return err
	}
	path = r.capturePath(origin, path)
	if err := persist(path); err != nil {
		return err
	}
	reserved = false
	// Acknowledged writes must submit reconciliation even at the capture deadline.
	r.observePathContext(context.WithoutCancel(ctx), origin, path, true)
	return nil
}

func (r *Resolver) capturePath(origin Origin, path string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if root := r.tries[origin]; root != nil {
		return root.capturePath(SplitPathSegments(path), path)
	}
	return path
}

func (r *Resolver) observePathContext(ctx context.Context, origin Origin, normalizedPath string, reserved bool) string {
	q := r.queue(origin)
	held := reserved
	defer func() {
		if held {
			<-q.slots
		}
	}()
	segments := SplitPathSegments(normalizedPath)
	if len(segments) == 0 || len(segments) > maxResolverSegments || len(normalizedPath) > 8192 || len(origin.Host) > 255 || len(origin.Scheme) > 8 {
		return normalizedPath
	}

	r.mu.Lock()
	if r.ctx.Err() != nil || ctx.Err() != nil {
		r.mu.Unlock()
		return normalizedPath
	}
	root, ok := r.tries[origin]
	if ok && reserved {
		resolved := root.capturePath(segments, normalizedPath)
		if resolved != normalizedPath {
			canonical := SplitPathSegments(resolved)
			if root.missingNodes(canonical) <= maxResolverNodes-r.nodes {
				r.nodes += root.observe(canonical)
			}
			// This writer committed after a concurrent trie collapse.
			select {
			case q.jobs <- mergeJob{origin: origin, sources: []string{normalizedPath}, target: resolved}:
				held = false
			case <-r.ctx.Done():
			}
			r.mu.Unlock()
			return resolved
		}
	}
	if !ok {
		if len(r.tries) >= maxResolverOrigins || r.nodes+len(segments)+1 > maxResolverNodes {
			r.mu.Unlock()
			return normalizedPath
		}
		root = newTrieNode()
		r.tries[origin] = root
		r.nodes++
	}
	if root.missingNodes(segments) > maxResolverNodes-r.nodes {
		r.mu.Unlock()
		return normalizedPath
	}
	r.nodes += root.observe(segments)

	result, shouldCollapse := root.checkCollapse()
	if !shouldCollapse {
		r.mu.Unlock()
		return normalizedPath
	}
	r.mu.Unlock()

	// Apply backpressure before changing the trie; an admitted collapse is never dropped.
	if !held {
		select {
		case q.slots <- struct{}{}:
			held = true
		case <-ctx.Done():
			return normalizedPath
		case <-r.ctx.Done():
			return normalizedPath
		}
	}
	r.mu.Lock()
	root = r.tries[origin]
	result, shouldCollapse = root.checkCollapse()
	if r.ctx.Err() != nil || ctx.Err() != nil {
		r.mu.Unlock()
		return normalizedPath
	}
	if !shouldCollapse {
		// A worker may have absorbed this path while queue admission was blocked.
		resolved := root.observedPath(segments, normalizedPath)
		r.mu.Unlock()
		return resolved
	}

	// Execute the collapse on the trie while still holding the lock.
	collapsedKeys := r.collapse(root, result.ParentSegments)
	if len(collapsedKeys) == 0 {
		r.mu.Unlock()
		return normalizedPath
	}

	sourcePrefixes, targetPrefix := collapsedPatterns(result.ParentSegments, collapsedKeys)
	// A global collapse can affect another branch; resolve only this inserted path.
	resolved := root.observedPath(segments, normalizedPath)
	// Keep submission ordered with trie updates for this origin.
	select {
	case q.jobs <- mergeJob{origin: origin, sources: sourcePrefixes, target: targetPrefix}:
		held = false
	case <-r.ctx.Done():
	}
	r.mu.Unlock()

	r.logger.Info().
		Strs("source_prefixes", sourcePrefixes).
		Str("target_prefix", targetPrefix).
		Str("host", origin.Host).
		Msg("endpoint collapse detected, scheduling merge")

	metrics.EndpointCollapses.Inc()

	return resolved
}

// RebuildFromDB populates the per-origin tries from existing DB recordings.
// This should be called once at startup before the proxy starts accepting
// traffic. Any detected collapses are executed synchronously.
func (r *Resolver) RebuildFromDB(ctx context.Context) error {
	// Shutdown also cancels startup database operations.
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	defer cancel()
	// Fence captures and merges while reading the unchanged catalogue.
	for i := range r.queues {
		if err := r.queues[i].writers.Acquire(ctx, captureWriters); err != nil {
			return err
		}
		defer r.queues[i].writers.Release(captureWriters)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	tries, origins, nodes, readErr := r.readCatalogue(ctx)
	if partial, ok := readErr.(*PartialCatalogueError); ok {
		// Incomplete samples never trigger startup corpus merges.
		r.tries, r.nodes = tries, nodes
		r.logger.Warn().Str("reason", partial.Reason).Int("rows", partial.Rows).
			Int("bytes", partial.Bytes).Int("origins", partial.Origins).Int("nodes", partial.Nodes).
			Msg("endpoint catalogue rebuild is partial; startup merges skipped")
		return partial
	}
	if readErr != nil {
		return readErr
	}
	// Pages are closed before SQL mutations can change their keyset.
	for _, origin := range origins {
		root := tries[origin]
		// Drain all detectable collapses.
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			result, ok := root.checkCollapse()
			if !ok {
				break
			}
			before := root.nodeCount()
			collapsedKeys := root.collapse(result.ParentSegments)
			nodes += root.nodeCount() - before
			if len(collapsedKeys) == 0 {
				break
			}
			sourcePrefixes, targetPrefix := collapsedPatterns(result.ParentSegments, collapsedKeys)

			r.logger.Info().
				Strs("source_prefixes", sourcePrefixes).
				Str("target_prefix", targetPrefix).
				Str("host", origin.Host).
				Msg("startup collapse detected, merging synchronously")

			mergeCtx, cancel := context.WithTimeout(ctx, mergeTimeout)
			n, mergeErr := r.merger.MergeRecordings(mergeCtx, origin, sourcePrefixes, targetPrefix)
			cancel()
			if mergeErr != nil {
				r.logger.Error().Err(mergeErr).
					Str("host", origin.Host).
					Str("target", targetPrefix).
					Msg("startup merge failed")
				return mergeErr
			} else if n > 0 {
				r.logger.Info().
					Int("merged", n).
					Str("target", targetPrefix).
					Msg("startup merge completed")
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.tries, r.nodes = tries, nodes
	return nil
}

// executeMerge runs a single merge and then drains any cascading collapses.
func (r *Resolver) executeMerge(origin Origin, sourcePrefixes []string, targetPrefix string) {
	n, err := r.persistMerge(origin, sourcePrefixes, targetPrefix)
	if err != nil {
		return
	}

	metrics.EndpointMerges.Add(float64(n))

	r.logger.Info().
		Int("merged", n).
		Str("target", targetPrefix).
		Msg("async merge completed")

	// Check for cascading collapses after the merge.
	r.drainCollapses(origin)
}

// drainCollapses checks and executes any further collapses in the origin trie.
func (r *Resolver) drainCollapses(origin Origin) {
	for {
		r.mu.Lock()
		if r.ctx.Err() != nil {
			r.mu.Unlock()
			return
		}
		root, ok := r.tries[origin]
		if !ok {
			r.mu.Unlock()
			return
		}
		result, shouldCollapse := root.checkCollapse()
		if !shouldCollapse {
			r.mu.Unlock()
			return
		}
		collapsedKeys := r.collapse(root, result.ParentSegments)
		r.mu.Unlock()

		if len(collapsedKeys) == 0 {
			return
		}

		sourcePrefixes, targetPrefix := collapsedPatterns(result.ParentSegments, collapsedKeys)

		r.logger.Info().
			Strs("source_prefixes", sourcePrefixes).
			Str("target_prefix", targetPrefix).
			Msg("cascading collapse detected")

		n, err := r.persistMerge(origin, sourcePrefixes, targetPrefix)
		if err != nil {
			return
		}

		if n > 0 {
			metrics.EndpointMerges.Add(float64(n))
			r.logger.Info().Int("merged", n).Str("target", targetPrefix).Msg("cascading merge completed")
		}
	}
}

// Keep the exact merge intent until SQL acknowledges it or the resolver shuts down.
// Retrying this idempotent catalogue rewrite never repeats traffic to the target.
func (r *Resolver) persistMerge(origin Origin, sources []string, target string) (int, error) {
	delay := 250 * time.Millisecond
	for {
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		ctx, cancel := context.WithTimeout(r.ctx, mergeTimeout)
		n, err := r.merger.MergeRecordings(ctx, origin, sources, target)
		cancel()
		if err == nil {
			return n, nil
		}
		if delay == 250*time.Millisecond {
			r.logger.Warn().Err(err).Msg("endpoint merge awaiting durable acknowledgement")
		}
		timer := time.NewTimer(delay)
		select {
		case <-r.ctx.Done():
			timer.Stop()
			return 0, r.ctx.Err()
		case <-timer.C:
		}
		delay = min(delay*2, 5*time.Second)
	}
}

// The state lock protects both the trie and aggregate allocation accounting.
func (r *Resolver) collapse(root *trieNode, parent []string) []string {
	before := root.nodeCount()
	keys := root.collapse(parent)
	r.nodes += root.nodeCount() - before
	return keys
}
