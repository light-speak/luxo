package api

import (
	"bytes"
	"context"
	"fmt"
	"sync"

	luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
	"github.com/light-speak/luxo/pkg/lux/luxolog"
)

// PreparedStreamHandler owns validated subscription inputs. It must not retain
// the borrowed Request or its buffers. WebSocket and RPC transports invoke it
// only after the ACK succeeds; direct OpenInternalStream calls schedule it immediately.
type PreparedStreamHandler func(context.Context, *Stream) error

// StreamPrepareFunc checks authorization and reads an owned typed snapshot before
// accepting a subscription. It must not start workers or acquire resources that
// require cleanup: transport failure or subscriber limits may discard its result.
type StreamPrepareFunc func(context.Context, *Request, any) (PreparedStreamHandler, error)

// PreparedStreamSource owns a ready remote subscription. Run starts forwarding
// only after ACK. Close must release resources without requiring Run to start;
// the router invokes it once, outside hub locks, including failed admission.
// A panic or abnormal exit is logged without a payload. Other releases continue.
// The application remains responsible for resources left by its failed cleanup.
type PreparedStreamSource struct {
	Run   PreparedStreamHandler
	Close func()
}

// StreamForwardPrepareFunc negotiates with the remote service before accepting
// the local subscription. It must honor ctx and not retain Request buffers.
// If it returns an error with Close set, the router still performs that cleanup.
type StreamForwardPrepareFunc func(context.Context, *Request, any) (PreparedStreamSource, error)

type streamHandlerRoute struct {
	handler        StreamHandlerFunc
	prepare        StreamPrepareFunc
	eventPrepare   func(context.Context, *Request, any) (func(*StreamSub), error)
	forwardPrepare StreamForwardPrepareFunc
}

type preparedStream struct {
	run     PreparedStreamHandler
	bind    func(*StreamSub)
	release func()
}

func (p preparedStream) valid() bool { return p.run != nil || p.bind != nil }

func (r streamHandlerRoute) preparesInputs() bool { return r.prepare != nil || r.eventPrepare != nil }

// HandleStreamPrepared registers a synchronous preparation boundary for a native
// stream. Errors reject the subscription, not an already acknowledged stream.
// Local JSON inputs stay JSON; only forwarding routes need Binary encoding.
func (rt *Router) HandleStreamPrepared(apiName string, prepare StreamPrepareFunc) {
	rt.streamHandlers[apiName] = streamHandlerRoute{prepare: prepare}
}

// HandleStreamForwarded registers an RPC preparation boundary. JSON requests
// are encoded once for forwarding; unlike local streams they are not read into
// a second generic parameter map or copied into a legacy StreamParams body.
func (rt *Router) HandleStreamForwarded(apiName string, prepare StreamForwardPrepareFunc) {
	rt.streamHandlers[apiName] = streamHandlerRoute{forwardPrepare: prepare}
}

func (rt *Router) prepareStreamHandler(ctx context.Context, req *Request) (preparedStream, any, error) {
	route, registered := rt.streamHandlers[req.API]
	hasPreparation := route.preparesInputs() || route.forwardPrepare != nil
	missingImplementation := registered && route.handler == nil && !hasPreparation
	if !hasPreparation && rt.IdentityExtractor == nil && IdentityExtractor == nil {
		if missingImplementation {
			return preparedStream{}, nil, missingStreamImplementation(req.API)
		}
		return preparedStream{}, nil, nil
	}
	task := streamPreparationTasks.Get().(*streamPreparationTask)
	task.input = streamPreparationInput{router: rt, route: route, ctx: ctx, req: req, missingImplementation: missingImplementation}
	task.result = streamPreparationResult{err: luxerrors.InternalError}
	task.done.Add(1)
	go task.runTask()
	task.done.Wait()
	result := task.result
	task.input = streamPreparationInput{}
	task.result = streamPreparationResult{}
	streamPreparationTasks.Put(task)
	return result.prepared, result.identity, result.err
}

type streamPreparationInput struct {
	ctx                   context.Context
	router                *Router
	req                   *Request
	route                 streamHandlerRoute
	missingImplementation bool
}

type streamPreparationResult struct {
	prepared preparedStream
	identity any
	err      error
}

type streamPreparationTask struct {
	done    sync.WaitGroup
	runTask func()
	input   streamPreparationInput
	result  streamPreparationResult
}

var streamPreparationTasks = sync.Pool{New: func() any {
	task := new(streamPreparationTask)
	task.runTask = task.run
	return task
}}

func (t *streamPreparationTask) run() {
	defer t.done.Done()
	// Leave the private error in place if application code panics or exits
	// this goroutine. The caller waits before returning its borrowed request.
	defer func() { _ = recover() }()
	input := t.input
	identity := input.router.identityFromCtx(input.ctx)
	prepared, err := input.route.prepareHandler(input.ctx, input.req, identity, input.missingImplementation)
	t.result = streamPreparationResult{prepared: prepared, identity: identity, err: err}
}

func (route streamHandlerRoute) prepareHandler(ctx context.Context, req *Request, identity any, missingImplementation bool) (preparedStream, error) {
	if route.forwardPrepare != nil {
		return prepareForwardedStream(ctx, req, identity, route.forwardPrepare)
	}
	if route.eventPrepare != nil {
		bind, err := route.eventPrepare(ctx, req, identity)
		return preparedStream{bind: bind}, err
	}
	prepare := route.prepare
	if prepare == nil {
		if missingImplementation {
			return preparedStream{}, missingStreamImplementation(req.API)
		}
		return preparedStream{}, nil
	}
	handler, err := prepare(ctx, req, identity)
	if err != nil {
		return preparedStream{}, err
	}
	if handler == nil {
		return preparedStream{}, fmt.Errorf("api: stream %q preparation returned no handler", req.API)
	}
	return preparedStream{run: handler}, nil
}

func missingStreamImplementation(apiName string) error {
	return fmt.Errorf("api: stream %q has no registered implementation", apiName)
}

func prepareForwardedStream(ctx context.Context, req *Request, identity any, prepare StreamForwardPrepareFunc) (preparedStream, error) {
	if err := ctx.Err(); err != nil {
		return preparedStream{}, err
	}
	source, err := prepare(ctx, req, identity)
	if err == nil && (source.Run == nil || source.Close == nil) {
		err = fmt.Errorf("api: stream %q preparation returned an incomplete source", req.API)
	}
	if err != nil {
		if source.Close != nil {
			releaseStreamSource(source.Close)
		}
		return preparedStream{}, err
	}
	return preparedStream{run: source.Run, release: source.Close}, nil
}

func preparedStreamFieldMask(req *Request, prepared preparedStream) []byte {
	if prepared.valid() {
		return bytes.Clone(req.FieldMask)
	}
	return req.FieldMask
}

func (rt *Router) streamInputValues(req *Request) map[string]any {
	if route := rt.streamHandlers[req.API]; route.preparesInputs() || route.forwardPrepare != nil {
		return nil
	}
	return binaryStreamParams(req)
}

// Cleanup is best-effort after ownership removal. Never retry a partially run
// callback or let one failure skip other subscriptions' resource releases.
func releaseStreamSource(release func()) {
	cleanup := streamSourceCleanups.Get().(*streamSourceCleanup)
	cleanup.release = release
	cleanup.done.Add(1)
	go cleanup.runTask()
	cleanup.done.Wait()
	streamSourceCleanups.Put(cleanup)
}

type streamSourceCleanup struct {
	done    sync.WaitGroup
	release func()
	runTask func()
}

var streamSourceCleanups = sync.Pool{New: func() any {
	cleanup := new(streamSourceCleanup)
	// Reuse the bound entry point for each isolated callback.
	cleanup.runTask = cleanup.run
	return cleanup
}}

func (c *streamSourceCleanup) run() {
	defer c.done.Done()
	returned := false
	defer func() {
		c.release = nil
		if recover() != nil {
			luxolog.Error("stream source cleanup panicked; resources may require application cleanup")
		} else if !returned {
			luxolog.Error("stream source cleanup exited without returning; resources may require application cleanup")
		}
	}()
	c.release()
	returned = true
}
