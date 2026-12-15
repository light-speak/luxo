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

enum _ResumeState { active, completed, cancelled }

final class ResumingStream<C, T> {
  final ResumableSessions sessions;
  final FutureOr<C> Function() cursor;
  final ResumeSubscription<C, T> subscribe;
  final void Function(T) onData;
  final void Function(LuxoError) onError;
  final void Function()? onDone;
  ResumeAttempt? _current;
  Timer? _timer;
  int _restarts = 0;
  _ResumeState _state = _ResumeState.active;
  bool get _stopped => _state != _ResumeState.active;

  ResumingStream(
    this.sessions,
    this.cursor,
    this.subscribe,
    this.onData,
    this.onError,
    this.onDone,
  );

  Future<void Function()> start() async {
    sessions.cancellations.add(_cancel);
    try {
      await _open();
    } catch (_) {
      if (_state == _ResumeState.cancelled) throw cancelledSubscription;
      _cancel();
      rethrow;
    }
    // The factory can suspend after ACK. A terminal frame completes an
    // established stream, but a session change invalidates the setup itself.
    if (_state == _ResumeState.cancelled) throw cancelledSubscription;
    return _cancel;
  }

  void _cancel() => _stop(_ResumeState.cancelled);

  void _stop(_ResumeState state) {
    if (_stopped) return;
    _state = state;
    sessions.cancellations.remove(_cancel);
    _timer?.cancel();
    final attempt = _current;
    _current = null;
    attempt?.cancel();
  }

  Future<void> _open() async {
    final checkpoint = await cursor();
    if (_stopped) throw cancelledSubscription;
    final attempt = ResumeAttempt();
    _current = attempt;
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
    } else {
      attempt.stop = stop;
    }
  }

  void _finish(ResumeAttempt attempt, LuxoError? error) {
    if (_current != attempt) return;
    _current = null;
    attempt.retired = true;
    if (error?.error == 'ServiceRestart' &&
        error?.code == 503 &&
        _restarts < 5) {
      _timer = Timer(reconnectDelay(_restarts++), _resume);
      return;
    }
    _stop(_ResumeState.completed);
    if (error == null) {
      onDone?.call();
    } else {
      onError(error);
    }
  }

  Future<void> _resume() async {
    _timer = null;
    if (_stopped) return;
    try {
      await _open();
    } catch (cause) {
      if (_stopped) return;
      _stop(_ResumeState.completed);
      final error = cause is LuxoError
          ? cause
          : const LuxoError('ResumeError', 0, 'subscription recovery failed');
      Zone.current.runUnaryGuarded(onError, error);
    }
  }
}
