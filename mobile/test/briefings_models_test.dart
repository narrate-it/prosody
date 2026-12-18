import 'package:flutter_test/flutter_test.dart';
import 'package:prosody/data/briefings_models.dart';

void main() {
  group('SubmissionIntent validation', () {
    test('admits a bounded script + audio intent', () {
      const intent = SubmissionIntent(
        title: 'Morning brief',
        source: 'A short source text.',
        instructions: 'Condense.',
      );
      expect(intent.validate(), isNull);
    });
    test('refuses an empty title or source', () {
      expect(
        const SubmissionIntent(title: '  ', source: 'x').validate(),
        isNotNull,
      );
      expect(
        const SubmissionIntent(title: 't', source: '  ').validate(),
        isNotNull,
      );
    });
    test('refuses control characters', () {
      expect(
        const SubmissionIntent(title: 't', source: 'a\x00b').validate(),
        isNotNull,
      );
    });
    test('refuses an over-long source', () {
      expect(
        SubmissionIntent(title: 't', source: 'x' * 200001).validate(),
        isNotNull,
      );
    });
  });

  group('PublishedScript', () {
    test('parses a published read', () {
      final script = PublishedScript.fromJson({
        'resource_id': '01a28703-8817-72cb-b13e-50edfba285ca',
        'title': 'Brief',
        'script': 'Spoken text.',
        'published_at': '2026-12-18T02:38:06.740823Z',
        'version': 5,
        'manifest': {'model': 'openai/gpt-4o-mini'},
      });
      expect(script.version, 5);
      expect(script.script, 'Spoken text.');
      expect(script.publishedAt.isUtc, isTrue);
    });
    test('refuses an empty script or bad version', () {
      expect(
        () => PublishedScript.fromJson({
          'resource_id': 'r',
          'title': 't',
          'script': '',
          'published_at': '2026-12-18T02:38:06Z',
          'version': 1,
          'manifest': {},
        }),
        throwsFormatException,
      );
    });
  });

  group('BriefingEntry journal round-trip', () {
    test('preserves published state and progress', () {
      final entry = BriefingEntry(
        resourceId: '01a28703-8817-72cb-b13e-50edfba285ca',
        title: 'Brief',
        submittedAt: DateTime.utc(2026, 12, 18),
        scriptPublishedAt: DateTime.utc(2026, 12, 18, 2, 38),
        audioPublishedAt: DateTime.utc(2026, 12, 18, 2, 39),
        audioSha256: 'a' * 64,
        audioBytes: 134208,
        audioDurationMs: 8385,
        positionMs: 4000,
        completed: false,
      );
      final restored = BriefingEntry.fromJson(entry.toJson());
      expect(restored.resourceId, entry.resourceId);
      expect(restored.playable, isTrue);
      expect(restored.audioDurationMs, 8385);
      expect(restored.positionMs, 4000);
      expect(restored.audioSha256, 'a' * 64);
    });
    test('a submitted but unpublished entry is not playable', () {
      final entry = BriefingEntry(
        resourceId: 'r',
        title: 't',
        submittedAt: DateTime.utc(2026, 12, 18),
      );
      expect(entry.playable, isFalse);
      expect(entry.scriptReady, isFalse);
      expect(BriefingEntry.fromJson(entry.toJson()).playable, isFalse);
    });
    test('refuses a malformed artifact hash', () {
      expect(
        () => BriefingEntry.fromJson({
          'resourceId': 'r',
          'title': 't',
          'submittedAt': '2026-12-18T00:00:00Z',
          'withAudio': true,
          'positionMs': 0,
          'completed': false,
          'audioSha256': 'zz',
        }),
        throwsFormatException,
      );
    });
  });
}
