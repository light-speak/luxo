import 'dart:async';
import 'dart:math';

import 'error.dart';

const _maxBackoffSeconds = 30;
final _reconnectRandom = Random();

Duration reconnectDelay(int attempt) {
  final ceiling = (1 << attempt).clamp(1, _maxBackoffSeconds) * 1000;
  final floor = (ceiling + 1) ~/ 2;
  return Duration(
    milliseconds: floor + _reconnectRandom.nextInt(ceiling - floor + 1),
  );
}

/// Open one subscription after [cursor], passing the callbacks through unchanged.
typedef ResumeSubscription<C, T> = Future<void Function()> Function(
  C cursor,
  void Function(T) onData,
  void Function(LuxoError) onError,
  void Function() onDone,
);

const cancelledSubscription = LuxoError(
  'CancelledError',
  0,
  'subscription cancelled',
);

final class ResumableSessions {
  final cancellations = <void Function()>{};
  // Weak keys let an in-flight generated call recognize retirement even if it
  // hasn't reached subscribe() yet. No state is retained for ordinary streams.
  final attempts = Expando<ResumeAttempt>();

  void cancelAll() {
    while (cancellations.isNotEmpty) {
      cancellations.first();
    }
  }
}

final class ResumeAttempt {
  bool retired = false;
  void Function()? stop;

  void cancel([void Function()? handle]) {
    retired = true;
    try {
      (handle ?? stop)?.call();
    } catch (_) {
      // Local retirement remains authoritative if the socket is gone.
    }
  }
}

final class ResumingStream<C, T> {
  final ResumableSessions sessions;
  final FutureOr<C> Function() cursor;
  final ResumeSubscription<C, T> subscribe;
  final void Function(T) onData;
  final void Function(LuxoError) onError;
  final void Function()? onDone;
  Completer<void Function()>? _setup;
  ResumeAttempt? _current;
  Timer? _timer;
  int _restarts = 0;
  bool _stopped = false;

  ResumingStream(
    this.sessions,
    this.cursor,
    this.subscribe,
    this.onData,
    this.onError,
    this.onDone,
  );

  Future<void Function()> start() {
    // The application can suspend in cursor() or after the ACK. Keep the
    // public result independent while still observing the factory to completion.
    final setup = _setup = Completer<void Function()>();
    sessions.cancellations.add(_cancel);
    unawaited(_open());
    return setup.future;
  }

  void _established() {
    _setup?.complete(_cancel);
    _setup = null;
  }

  void _cancel() {
    _setup?.completeError(cancelledSubscription);
    _setup = null;
    _stop();
  }

  void _stop() {
    if (_stopped) return;
    _stopped = true;
    sessions.cancellations.remove(_cancel);
    _timer?.cancel();
    final attempt = _current;
    _current = null;
    attempt?.cancel();
  }

  Future<void> _open() async {
    _timer = null;
    if (_stopped) return;
    final attempt = ResumeAttempt();
    _current = attempt;
    try {
      final checkpoint = await cursor();
      if (attempt.retired) return;
      void fail(LuxoError error) => _finish(attempt, error);
      sessions.attempts[fail] = attempt;
      final stop = await subscribe(
        checkpoint,
        (value) {
          if (_current != attempt) return;
          onData(value);
          _restarts = 0;
        },
        fail,
        () => _finish(attempt, null),
      );
      // A stream can terminate between the ACK and delivery of its handle.
      if (attempt.retired) {
        attempt.cancel(stop);
        return;
      }
      attempt.stop = stop;
      _established();
    } catch (cause, stack) {
      // A replacement may already be delivering events.
      if (_current != attempt) return;
      _openFailed(cause, stack);
    }
  }

  void _finish(ResumeAttempt attempt, LuxoError? error) {
    if (_current != attempt) return;
    // Only acknowledged subscriptions receive terminal callbacks. Rejections
    // before the ACK instead fail the factory's future.
    _established();
    _current = null;
    attempt.retired = true;
    if (error?.error == 'ServiceRestart' &&
        error?.code == 503 &&
        _restarts < 5) {
      _timer = Timer(reconnectDelay(_restarts++), _open);
      return;
    }
    _stop();
    if (error == null) {
      onDone?.call();
    } else {
      onError(error);
    }
  }

  void _openFailed(Object cause, StackTrace stack) {
    final setup = _setup;
    _setup = null;
    _stop();
    if (setup != null) {
      setup.completeError(cause, stack);
      return;
    }
    final error = cause is LuxoError
        ? cause
        : const LuxoError('ResumeError', 0, 'subscription recovery failed');
    Zone.current.runUnaryGuarded(onError, error);
  }
}
