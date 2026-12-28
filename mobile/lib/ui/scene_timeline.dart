/// One tile per topic in assets/scenes.png, in reading order.
enum Scene { dawn, computing, city, weather, travel, space }

final _topics = <Scene, RegExp>{
  Scene.computing: RegExp(
    r'\b(ai|software|tech|technology|chip|chips|model|robot|code|app|computing)\b',
  ),
  Scene.weather: RegExp(
    r'\b(rain|wind|climate|storm|energy|weather|temperature|forecast|sunny)\b',
  ),
  Scene.travel: RegExp(
    r'\b(train|traffic|travel|flight|airport|trip|commute|transit|drive)\b',
  ),
  Scene.space: RegExp(
    r'\b(space|planet|night|moon|orbit|evening|science|stars)\b',
  ),
  Scene.city: RegExp(
    r'\b(business|market|markets|city|office|meeting|stocks|finance|work|economy)\b',
  ),
  Scene.dawn: RegExp(r'\b(morning|sunrise|dawn|today|mountain)\b'),
};

Scene sceneFor(String text, Scene fallback) {
  final lower = text.toLowerCase();
  for (final topic in _topics.entries) {
    if (topic.value.hasMatch(lower)) return topic.key;
  }
  return fallback;
}

/// Audio has no word timestamps. Group adjacent words into roughly 9-second
/// windows. Seeking uses the same deterministic mapping as normal playback.
class SceneTimeline {
  final List<Scene> scenes;
  final List<String> phrases;

  SceneTimeline._(this.scenes, this.phrases);

  factory SceneTimeline(String title, String script, Duration duration) {
    final words = script.trim().split(RegExp(r'\s+'));
    final count = (duration.inMilliseconds / 9000).ceil().clamp(
      1,
      words.length,
    );
    final cover = sceneFor(title, Scene.dawn);
    final scenes = <Scene>[];
    for (var i = 0; i < count; i++) {
      final text = words
          .sublist(i * words.length ~/ count, (i + 1) * words.length ~/ count)
          .join(' ');
      final fallback = Scene.values[(cover.index + i) % Scene.values.length];
      scenes.add(sceneFor(text, fallback));
    }
    final phrases = <String>[];
    for (var i = 0; i < words.length; i += 8) {
      phrases.add(words.skip(i).take(8).join(' '));
    }
    return SceneTimeline._(scenes, phrases);
  }

  Scene scene(double progress) =>
      scenes[(progress * scenes.length).floor().clamp(0, scenes.length - 1)];

  String phrase(double progress) =>
      phrases[(progress * phrases.length).floor().clamp(0, phrases.length - 1)];
}
