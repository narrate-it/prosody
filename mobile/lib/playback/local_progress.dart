import 'dart:async';

import '../data/briefings_journal.dart';
import 'handler.dart';

/// Persists listening position to the local journal (the live operations surface
/// has no server progress route). It records the current briefing's position
/// periodically, on selection change, on completion and on close. Position is
/// local truth for resume; it is never reported to an agent endpoint.
class LocalProgressRecorder {
  final BriefingsStore journal;
  final String workspace;
  final String person;
  final ProsodyPlayback handler;
  Timer? _timer;
  bool _closed = false, _writing = false, _completedCurrent = false;
  (String, String)? _lastItem;
  int? _lastPosition;
  Future<void>? _pending;

  LocalProgressRecorder(
    this.journal,
    this.workspace,
    this.person,
    this.handler,
  ) {
    handler.location.addListener(_changed);
    handler.completed.addListener(_completed);
    _timer = Timer.periodic(const Duration(seconds: 5), (_) => _sample());
  }

  (String, String)? get _current {
    final item = handler.current;
    return item == null ? null : (item.id, item.renditionId);
  }

  void _changed() {
    final previous = _lastItem;
    final previousPosition = _lastPosition;
    final previousCompleted = _completedCurrent;
    _lastItem = _current;
    _lastPosition = null;
    _completedCurrent = false;
    if (previous != null && previousPosition != null && previous != _lastItem) {
      unawaited(
        _write(previous, previousPosition, completed: previousCompleted),
      );
    }
  }

  /// Capture before the decoder clears its position. Never persist a
  /// placeholder zero while a resumed track is still being prepared.
  Future<void> checkpoint() async {
    final item = _current;
    if (_closed || item == null) return;
    final position = handler.position.inMilliseconds;
    if (position <= 0 || _completedCurrent) return;
    _lastPosition = position;
    await _pending;
    if (_closed || _current != item || _completedCurrent) return;
    await _write(item, position);
  }

  void _sample() {
    if (_closed) return;
    final item = _current;
    if (item == null) return;
    _lastPosition = handler.position.inMilliseconds;
    unawaited(_write(item, _lastPosition!, completed: _completedCurrent));
  }

  void _completed() {
    final item = _current;
    if (item == null) return;
    _completedCurrent = true;
    _lastPosition = handler.duration.inMilliseconds;
    unawaited(_write(item, _lastPosition!, completed: true));
  }

  Future<void> _write(
    (String, String) item,
    int positionMs, {
    bool completed = false,
  }) {
    if (_closed || _writing) return Future.value();
    _writing = true;
    final operation = () async {
      try {
        await journal.saveProgress(
          workspace,
          person,
          item.$1,
          renditionId: item.$2,
          positionMs: positionMs,
          completed: completed,
        );
      } catch (_) {
        // A local write failure must not interrupt playback; resume falls back
        // to the last persisted position.
      } finally {
        _writing = false;
      }
    }();
    _pending = operation;
    return operation;
  }

  /// Flushes the current position and stops recording.
  Future<void> close() async {
    if (_closed) return;
    _timer?.cancel();
    handler.location.removeListener(_changed);
    handler.completed.removeListener(_completed);
    // Let any in-flight write settle so the final flush is not dropped by the
    // single-flight guard, then record the last position.
    await _pending;
    final item = _current;
    final position = handler.position.inMilliseconds;
    if (item != null) {
      await _write(item, position, completed: _completedCurrent);
    }
    _closed = true;
  }
}
