import 'package:flutter/material.dart';

import 'scene_timeline.dart';

/// Crop inside each tile before scaling so adjacent illustrations never bleed.
class SceneArt extends StatelessWidget {
  final Scene scene;
  final double progress;
  const SceneArt({super.key, required this.scene, this.progress = 0});

  @override
  Widget build(BuildContext context) {
    final still = MediaQuery.disableAnimationsOf(context);
    return ExcludeSemantics(
      child: AnimatedSwitcher(
        duration: still ? Duration.zero : const Duration(milliseconds: 520),
        layoutBuilder: (current, previous) =>
            Stack(fit: StackFit.expand, children: [...previous, ?current]),
        child: LayoutBuilder(
          key: ValueKey(scene),
          builder: (context, bounds) {
            final size = bounds.biggest.longestSide * 1.02;
            final x = scene.index % 3;
            final y = scene.index ~/ 3;
            return ClipRect(
              child: TweenAnimationBuilder<double>(
                tween: Tween(begin: progress, end: progress),
                duration: still
                    ? Duration.zero
                    : const Duration(milliseconds: 180),
                builder: (context, value, child) {
                  final phase = still ? 0.0 : (value * 2 - 1);
                  return Transform.scale(
                    scale: 1.06 + phase * .05,
                    child: OverflowBox(
                      minWidth: size * 3,
                      maxWidth: size * 3,
                      minHeight: size * 2,
                      maxHeight: size * 2,
                      child: Transform.translate(
                        offset: Offset(
                          (1 - x) * size +
                              phase * (size - bounds.maxWidth) * .16,
                          (.5 - y) * size,
                        ),
                        child: child,
                      ),
                    ),
                  );
                },
                child: Image.asset('assets/scenes.png', fit: BoxFit.fill),
              ),
            );
          },
        ),
      ),
    );
  }
}
