import 'package:flutter/material.dart';

import '../data/briefings_models.dart';
import '../playback/handler.dart';
import 'scene_art.dart';
import 'scene_timeline.dart';

class BriefingScene extends StatelessWidget {
  final BriefingEntry entry;
  final ProsodyPlayback playback;
  final SceneTimeline? timeline;
  final VoidCallback onTap, onRead;
  final String status;
  final bool busy;
  const BriefingScene({
    super.key,
    required this.entry,
    required this.playback,
    required this.timeline,
    required this.onTap,
    required this.onRead,
    required this.status,
    required this.busy,
  });

  String _time(int ms) =>
      '${ms ~/ 60000}:${(ms ~/ 1000 % 60).toString().padLeft(2, '0')}';

  @override
  Widget build(BuildContext context) => StreamBuilder(
    stream: playback.playbackState,
    builder: (context, snapshot) {
      final active =
          playback.current?.id == entry.resourceId &&
          playback.current?.renditionId == entry.audioSha256;
      final playing = active && playback.isPlaying;
      final length = active
          ? playback.duration.inMilliseconds
          : entry.audioDurationMs ?? 0;
      final position =
          (active ? playback.position.inMilliseconds : entry.positionMs).clamp(
            0,
            length,
          );
      final fraction = length == 0 ? 0.0 : position / length;
      final art =
          timeline?.scene(fraction) ??
          sceneFor(
            entry.title,
            Scene.values[entry.resourceId.hashCode % Scene.values.length],
          );
      final phrase = active ? timeline?.phrase(fraction) ?? '' : '';
      return GestureDetector(
        behavior: HitTestBehavior.opaque,
        onTap: onTap,
        onHorizontalDragEnd: (drag) {
          if ((drag.primaryVelocity ?? 0) < -180) onRead();
        },
        child: Stack(
          fit: StackFit.expand,
          children: [
            SceneArt(scene: art, progress: fraction),
            const DecoratedBox(
              decoration: BoxDecoration(
                gradient: LinearGradient(
                  begin: Alignment.topCenter,
                  end: Alignment.bottomCenter,
                  stops: [0, .24, .5, .87, 1],
                  colors: [
                    Color(0x99000000),
                    Colors.transparent,
                    Color(0x22040912),
                    Color(0xED060913),
                    Color(0xFF060913),
                  ],
                ),
              ),
            ),
            SafeArea(
              minimum: const EdgeInsets.fromLTRB(22, 12, 22, 16),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  const SizedBox(height: 54),
                  Expanded(
                    child: Align(
                      alignment: Alignment.bottomLeft,
                      child: SingleChildScrollView(
                        physics: const NeverScrollableScrollPhysics(),
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          mainAxisSize: MainAxisSize.min,
                          children: [
                            Row(
                              children: [
                                const Icon(
                                  Icons.graphic_eq_rounded,
                                  size: 18,
                                  color: Color(0xFFAAEDDC),
                                ),
                                const SizedBox(width: 8),
                                Expanded(
                                  child: Text(
                                    active
                                        ? (playback.failure.value ??
                                              (playing
                                                  ? 'Now playing'
                                                  : 'Paused'))
                                        : status,
                                    style: const TextStyle(
                                      color: Color(0xFFAAEDDC),
                                      fontWeight: FontWeight.w700,
                                    ),
                                  ),
                                ),
                              ],
                            ),
                            const SizedBox(height: 12),
                            Text(
                              entry.title,
                              maxLines: 3,
                              overflow: TextOverflow.ellipsis,
                              style: const TextStyle(
                                color: Colors.white,
                                fontSize: 34,
                                height: 1.06,
                                letterSpacing: -1,
                                fontWeight: FontWeight.w800,
                              ),
                            ),
                            if (phrase.isNotEmpty)
                              Padding(
                                padding: const EdgeInsets.only(top: 14),
                                child: Text(
                                  phrase,
                                  maxLines: 3,
                                  overflow: TextOverflow.ellipsis,
                                  style: const TextStyle(
                                    color: Colors.white,
                                    fontSize: 19,
                                    height: 1.35,
                                  ),
                                ),
                              ),
                          ],
                        ),
                      ),
                    ),
                  ),
                  const SizedBox(height: 14),
                  if (active && length > 0)
                    SliderTheme(
                      data: SliderTheme.of(context).copyWith(
                        trackHeight: 3,
                        overlayShape: SliderComponentShape.noOverlay,
                        thumbShape: const RoundSliderThumbShape(
                          enabledThumbRadius: 5,
                        ),
                      ),
                      child: Slider(
                        value: fraction,
                        activeColor: const Color(0xFFAAEDDC),
                        inactiveColor: Colors.white30,
                        onChanged: (v) async {
                          await playback.seekSegment(
                            Duration(milliseconds: (length * v).round()),
                          );
                        },
                      ),
                    ),
                  Row(
                    children: [
                      if (busy)
                        const Padding(
                          padding: EdgeInsets.all(12),
                          child: SizedBox.square(
                            dimension: 28,
                            child: CircularProgressIndicator(
                              color: Colors.white,
                            ),
                          ),
                        )
                      else if (entry.playable)
                        IconButton(
                          tooltip: playing ? 'Pause' : 'Play',
                          iconSize: 44,
                          color: Colors.white,
                          onPressed: onTap,
                          icon: Icon(
                            playing
                                ? Icons.pause_circle_outline_rounded
                                : Icons.play_circle_outline_rounded,
                          ),
                        ),
                      if (length > 0)
                        Text(
                          '${_time(position)}  /  ${_time(length)}',
                          style: const TextStyle(color: Colors.white70),
                        ),
                      const Spacer(),
                      IconButton(
                        tooltip: 'Read briefing',
                        color: Colors.white,
                        onPressed: onRead,
                        icon: const Icon(Icons.article_outlined),
                      ),
                    ],
                  ),
                ],
              ),
            ),
          ],
        ),
      );
    },
  );
}
