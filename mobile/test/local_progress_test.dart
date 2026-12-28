import 'dart:async';
import 'dart:io';

import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:just_audio/just_audio.dart' as audio;
import 'package:prosody/data/briefings_journal.dart';
import 'package:prosody/data/briefings_models.dart';
import 'package:prosody/data/models.dart';
import 'package:prosody/playback/handler.dart';
import 'package:prosody/playback/local_progress.dart';

class _Audio extends Fake implements audio.AudioPlayer {
  Duration positionValue = Duration.zero;
  @override
  Future<Duration?> setFilePath(
    String path, {
    Duration? initialPosition,
    bool preload = true,
    dynamic tag,
  }) async {
    return const Duration(seconds: 8);
  }

  @override
  Future<void> stop() async {}
  @override
  Future<void> pause() async {}
  @override
  Future<void> play() async {}
  @override
  Future<void> dispose() async {}
  @override
  Future<void> seek(Duration? position, {int? index}) async {}
  @override
  double get speed => 1;
  @override
  Duration get position => positionValue;
  @override
  Duration get bufferedPosition => Duration.zero;
  @override
  audio.ProcessingState get processingState => audio.ProcessingState.ready;
  @override
  Stream<audio.PlayerState> get playerStateStream => const Stream.empty();
  @override
  Stream<Duration> get positionStream => const Stream.empty();
  @override
  Stream<audio.PlayerException> get errorStream => const Stream.empty();
}

Briefing _briefing() => Briefing(
  id: 'resource-1',
  renditionId: 'a' * 64,
  title: 'Brief',
  agent: 'Prosody',
  status: 'ready',
  source: '',
  script: '',
  segments: [
    Segment(
      id: 'audio',
      kind: 'audio',
      media: Uri.file('/private/tmp/b.mp3'),
      duration: const Duration(seconds: 8),
    ),
  ],
);

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  const channel = MethodChannel('com.ryanheise.audio_session');
  late Directory root;
  late BriefingsJournal journal;

  setUp(() async {
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(channel, (call) async => null);
    root = await Directory.systemTemp.createTemp('prosody-progress-test');
    journal = BriefingsJournal(root);
    await journal.add(
      'w',
      'p',
      BriefingEntry(
        resourceId: 'resource-1',
        audioSha256: 'a' * 64,
        title: 'Brief',
        submittedAt: DateTime.utc(2026, 12, 18),
      ),
    );
  });
  tearDown(() async {
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(channel, null);
    if (await root.exists()) await root.delete(recursive: true);
  });

  test('a swipe before the first sample preserves the live position', () async {
    final player = _Audio();
    final handler = ProsodyPlayback(audioPlayer: player);
    final recorder = LocalProgressRecorder(journal, 'w', 'p', handler);
    await handler.replaceFeed([_briefing()]);
    player.positionValue = const Duration(milliseconds: 4250);
    await recorder.checkpoint();
    await handler.stop();
    await recorder.close();
    expect((await journal.load('w', 'p')).single.positionMs, 4250);
    await handler.dispose();
  });

  test('close flushes the current listening position to the journal', () async {
    final player = _Audio()..positionValue = const Duration(seconds: 3);
    final handler = ProsodyPlayback(audioPlayer: player);
    await handler
        .replaceFeed([_briefing()])
        .timeout(const Duration(seconds: 3));
    final recorder = LocalProgressRecorder(journal, 'w', 'p', handler);
    await recorder.close();
    final entry = (await journal.load('w', 'p')).single;
    expect(entry.positionMs, 3000);
    await handler.dispose().timeout(const Duration(seconds: 3));
  });

  test('completion records the finished position', () async {
    final player = _Audio()..positionValue = const Duration(seconds: 8);
    final handler = ProsodyPlayback(audioPlayer: player);
    await handler
        .replaceFeed([_briefing()])
        .timeout(const Duration(seconds: 3));
    final recorder = LocalProgressRecorder(journal, 'w', 'p', handler);
    // Drive the completion signal the handler emits at end of media.
    handler.completed.value++;
    await Future<void>.delayed(Duration.zero);
    await recorder.close();
    final entry = (await journal.load('w', 'p')).single;
    expect(entry.completed, isTrue);
    expect(entry.positionMs, 8000);
    await handler.dispose().timeout(const Duration(seconds: 3));
  });
}
