import 'dart:async';

import 'package:audio_service/audio_service.dart';
import 'package:flutter/material.dart';

import '../playback/handler.dart';

/// Full-screen player for the live briefings queue. It reflects the shared
/// [ProsodyPlayback] handler (lock-screen/now-playing, interruption resume and
/// queue navigation are owned by the handler); this screen is the visible
/// scrubber/controls and the published script text.
class BriefingsPlayer extends StatefulWidget {
  final ProsodyPlayback handler;
  const BriefingsPlayer({super.key, required this.handler});
  @override
  State<BriefingsPlayer> createState() => _BriefingsPlayerState();
}

class _BriefingsPlayerState extends State<BriefingsPlayer> {
  double? _drag;
  StreamSubscription<PlaybackState>? _subscription;

  @override
  void initState() {
    super.initState();
    _subscription = widget.handler.playbackState.listen((_) {
      if (mounted) setState(() {});
    });
    widget.handler.location.addListener(_location);
  }

  void _location() {
    if (mounted) setState(() => _drag = null);
  }

  @override
  void dispose() {
    widget.handler.location.removeListener(_location);
    unawaited(_subscription?.cancel());
    super.dispose();
  }

  String _format(Duration value) =>
      '${value.inMinutes}:${(value.inSeconds % 60).toString().padLeft(2, '0')}';

  Future<void> _skip(Duration delta) async {
    final handler = widget.handler;
    final milliseconds = (handler.position + delta).inMilliseconds.clamp(
      0,
      handler.duration.inMilliseconds,
    );
    await handler.seekSegment(Duration(milliseconds: milliseconds));
  }

  @override
  Widget build(BuildContext context) {
    final handler = widget.handler;
    final item = handler.current;
    final state = handler.playbackState.value;
    final playing = state.playing;
    final duration = handler.duration;
    final maximum = duration.inMilliseconds.toDouble();
    final position =
        (_drag ?? handler.position.inMilliseconds.toDouble()).clamp(
          0.0,
          maximum > 0 ? maximum : 1.0,
        );
    return Scaffold(
      appBar: AppBar(title: const Text('Now playing')),
      body: item == null
          ? const Center(child: Text('Nothing is playing.'))
          : SafeArea(
              child: Padding(
                padding: const EdgeInsets.fromLTRB(28, 12, 28, 24),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      item.agent.toUpperCase(),
                      style: const TextStyle(
                        letterSpacing: 2,
                        fontSize: 11,
                        fontWeight: FontWeight.w600,
                      ),
                    ),
                    const SizedBox(height: 12),
                    Text(
                      item.title,
                      style: Theme.of(context).textTheme.headlineMedium,
                      maxLines: 3,
                      overflow: TextOverflow.ellipsis,
                    ),
                    const SizedBox(height: 8),
                    if (handler.failure.value != null)
                      Text(
                        handler.failure.value!,
                        style: TextStyle(
                          color: Theme.of(context).colorScheme.error,
                        ),
                      ),
                    const Spacer(),
                    Slider(
                      value: position,
                      max: maximum > 0 ? maximum : 1,
                      onChangeStart: (_) => setState(() => _drag = position),
                      onChanged: (value) => setState(() => _drag = value),
                      onChangeEnd: (value) async {
                        setState(() => _drag = value);
                        await handler.seekSegment(
                          Duration(milliseconds: value.round()),
                        );
                        if (mounted) setState(() => _drag = null);
                      },
                      label: _format(Duration(milliseconds: position.round())),
                    ),
                    Row(
                      mainAxisAlignment: MainAxisAlignment.spaceBetween,
                      children: [
                        Text(_format(Duration(milliseconds: position.round()))),
                        Text(_format(duration)),
                      ],
                    ),
                    const SizedBox(height: 12),
                    Row(
                      mainAxisAlignment: MainAxisAlignment.center,
                      children: [
                        IconButton(
                          tooltip: 'Previous briefing',
                          icon: const Icon(Icons.skip_previous_rounded),
                          onPressed: handler.location.value.item > 0
                              ? () => unawaited(handler.skipToPrevious())
                              : null,
                        ),
                        IconButton(
                          tooltip: 'Back 10 seconds',
                          icon: const Icon(Icons.replay_10),
                          onPressed: () => unawaited(_skip(const Duration(seconds: -10))),
                        ),
                        const SizedBox(width: 8),
                        IconButton.filled(
                          iconSize: 48,
                          tooltip: playing ? 'Pause' : 'Play',
                          onPressed: () => unawaited(
                            playing ? handler.pause() : handler.play(),
                          ),
                          icon: Icon(
                            playing
                                ? Icons.pause_rounded
                                : Icons.play_arrow_rounded,
                          ),
                        ),
                        const SizedBox(width: 8),
                        IconButton(
                          tooltip: 'Forward 10 seconds',
                          icon: const Icon(Icons.forward_10),
                          onPressed: () => unawaited(_skip(const Duration(seconds: 10))),
                        ),
                        IconButton(
                          tooltip: 'Next briefing',
                          icon: const Icon(Icons.skip_next_rounded),
                          onPressed:
                              handler.location.value.item + 1 < handler.queue.value.length
                              ? () => unawaited(handler.skipToNext())
                              : null,
                        ),
                      ],
                    ),
                    const Spacer(),
                    if (item.script.isNotEmpty)
                      Expanded(
                        flex: 2,
                        child: SingleChildScrollView(
                          child: SelectableText(
                            item.script,
                            style: const TextStyle(fontSize: 16, height: 1.6),
                          ),
                        ),
                      ),
                  ],
                ),
              ),
            ),
    );
  }
}
