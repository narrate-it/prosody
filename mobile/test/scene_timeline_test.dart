import 'package:flutter_test/flutter_test.dart';
import 'package:prosody/ui/scene_timeline.dart';

void main() {
  test('seeking selects a repeatable topic and clamps both endpoints', () {
    final timeline = SceneTimeline(
      'Update',
      'Morning dawn commute train rain storm',
      const Duration(seconds: 27),
    );
    expect(timeline.scene(1), Scene.weather);
    expect(timeline.scene(.4), Scene.travel);
    expect(timeline.scene(-1), Scene.dawn);
    expect(timeline.scene(.9), Scene.weather);
  });

  test('empty script uses title artwork without a caption', () {
    final timeline = SceneTimeline('AI news', '', Duration.zero);
    expect(timeline.scene(0), Scene.computing);
    expect(timeline.phrase(1), isEmpty);
  });

  test('last caption includes the remainder of the script', () {
    final timeline = SceneTimeline(
      'Update',
      'one two three four five six seven eight nine ten',
      const Duration(seconds: 8),
    );
    expect(timeline.phrase(1), 'nine ten');
    expect(timeline.phrase(0), startsWith('one two'));
  });
}
