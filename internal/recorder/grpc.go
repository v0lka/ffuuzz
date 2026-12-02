package recorder

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// GRPCRecordingWriter persists native RPC captures without managing campaigns.
type GRPCRecordingWriter interface {
	Record(context.Context, string, *model.GRPCReplayResult) (*model.GRPCRecording, error)
}

type GRPCSchemaResolver interface {
	FindByMethod(context.Context, string) (*model.GRPCSchema, error)
}

const grpcCaptureJobs = 32
const grpcCaptureBytes = 16 << 20

var errGRPCCaptureBusy = errors.New("gRPC capture queue capacity reached")

type grpcCaptureJob struct {
	target string
	result *model.GRPCReplayResult
	bytes  int64
}

type GRPCRecorder struct {
	writer  GRPCRecordingWriter
	schemas GRPCSchemaResolver
	capture *captureTracker
	logger  zerolog.Logger
	mu      sync.Mutex
	jobs    chan grpcCaptureJob
	closed  bool
	pending int
	bytes   int64
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
}

// GRPCRecorder shares the database capture counters with the HTTP recorder.
func (d *DBRecorder) GRPCRecorder(writer GRPCRecordingWriter, schemas GRPCSchemaResolver) *GRPCRecorder {
	ctx, cancel := context.WithCancel(context.Background())
	r := &GRPCRecorder{writer: writer, schemas: schemas, capture: d.capture, logger: d.logger,
		jobs: make(chan grpcCaptureJob, grpcCaptureJobs), ctx: ctx, cancel: cancel, done: make(chan struct{})}
	go r.run()
	return r
}

// Submit transfers result ownership only on success. It never waits for storage.
// Count and byte limits include the active write as well as queued captures.
func (r *GRPCRecorder) Submit(target string, result *model.GRPCReplayResult) error {
	r.capture.begin()
	if result == nil {
		r.capture.finish(model.ErrGRPCInput, model.CaptureInvalidRecord)
		return model.ErrGRPCInput
	}
	size := grpcCaptureSize(target, result)
	r.mu.Lock()
	var err error
	switch {
	case r.closed:
		err = os.ErrClosed
	case r.pending >= grpcCaptureJobs || size > grpcCaptureBytes-r.bytes:
		err = errGRPCCaptureBusy
	}
	if err == nil {
		r.pending++
		r.bytes += size
		// Admission counts the active write, so the buffered send cannot block.
		r.jobs <- grpcCaptureJob{target: target, result: result, bytes: size}
	}
	r.mu.Unlock()
	if err != nil {
		// Admission performs no log or storage I/O on the client response path.
		r.capture.finish(err, "")
	}
	return err
}

// One consumer owns schema enrichment and SQL, retaining no client stream.
func (r *GRPCRecorder) run() {
	defer close(r.done)
	defer r.cancel()
	for job := range r.jobs {
		err := r.persist(job)
		r.finish(err, "")
		r.mu.Lock()
		r.pending--
		r.bytes -= job.bytes
		r.mu.Unlock()
		job.result = nil
		job.target = ""
	}
}

func (r *GRPCRecorder) persist(job grpcCaptureJob) error {
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	// Advisory lookup uses only the saved schema registry, never discovery.
	if r.schemas != nil {
		lookup, done := context.WithTimeout(ctx, time.Second)
		schema, err := r.schemas.FindByMethod(lookup, job.result.Exchange.Method)
		done()
		if err == nil && schema != nil {
			job.result.Exchange.SchemaID = schema.ID
			for _, method := range schema.Methods {
				if method.Path == job.result.Exchange.Method {
					job.result.Exchange.ClientStreaming = method.ClientStreaming
					job.result.Exchange.ServerStreaming = method.ServerStreaming
					break
				}
			}
		}
	}
	_, err := r.writer.Record(ctx, job.target, job.result)
	return err
}

func (r *GRPCRecorder) finish(err error, reason model.CaptureFailureReason) {
	r.capture.finish(err, reason)
	if err != nil {
		// Payloads, URLs and storage errors never enter public diagnostics or logs.
		r.logger.Error().Msg("gRPC recording could not be retained; inspect capture status")
	}
}

// The proxy drains first; accepted captures then keep SQL access until completion.
func (r *GRPCRecorder) Close(ctx context.Context) error {
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		close(r.jobs)
	}
	r.mu.Unlock()
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		r.cancel()
		return ctx.Err()
	}
}

// Charge payloads and collection overhead; oversized captures cannot enter the queue.
func grpcCaptureSize(target string, result *model.GRPCReplayResult) int64 {
	ex := &result.Exchange
	size := int64(512 + len(target) + len(ex.Method) + len(ex.SchemaID) + len(ex.StatusMessage) + len(ex.StatusDetails))
	for _, messages := range [][]model.GRPCMessage{ex.Requests, ex.Responses} {
		for _, message := range messages {
			size += int64(64 + len(message.Payload))
			if size > grpcCaptureBytes {
				return size
			}
		}
	}
	for _, metadata := range []map[string][][]byte{ex.RequestMetadata, ex.ResponseHeaders, ex.ResponseTrailers} {
		for key, values := range metadata {
			size += int64(128 + len(key))
			if size > grpcCaptureBytes {
				return size
			}
			for _, value := range values {
				size += int64(24 + len(value))
				if size > grpcCaptureBytes {
					return size
				}
			}
		}
	}
	return size
}
