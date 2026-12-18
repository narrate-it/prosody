import 'dart:async';

import 'package:audio_session/audio_session.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:just_audio/just_audio.dart' as audio;
import 'package:prosody/data/models.dart';
import 'package:prosody/playback/handler.dart';

/// A fake player that records how a segment's media was loaded. The live
/// operations lane buffers a private artifact to an app-private file and plays
/// it via a file:// segment; no public URL is ever handed to the decoder.
class _RecordingAudio extends Fake implements audio.AudioPlayer {
  final filePaths = <String>[];
  final urls = <String>[];
  int plays = 0, pauses = 0;
  @override
  Future<Duration?> setFilePath(
    String path, {
    Duration? initialPosition,
    bool preload = true,
    dynamic tag,
  }) async {
    filePaths.add(path);
    return const Duration(seconds: 8);
  }

  @override
  Future<Duration?> setUrl(
    String url, {
    Map<String, String>? headers,
    Duration? initialPosition,
    bool preload = true,
    dynamic tag,
  }) async {
    urls.add(url);
    return const Duration(seconds: 8);
  }

  @override
  Future<void> stop() async {}
  @override
  Future<void> pause() async {
    pauses++;
  }
  @override
  Future<void> play() async {
    plays++;
  }
  @override
  Future<void> dispose() async {}
  @override
  Future<void> seek(Duration? position, {int? index}) async {}
  @override
  double get speed => 1;
  @override
  Duration get position => Duration.zero;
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

Briefing _localBriefing(String path) => Briefing(
  id: 'resource-1',
  renditionId: 'sha',
  title: 'Private briefing',
  agent: 'Prosody',
  status: 'ready',
  source: '',
  script: 'Spoken text.',
  segments: [
    Segment(
      id: 'audio',
      kind: 'audio',
      media: Uri.file(path),
      duration: const Duration(seconds: 8),
    ),
  ],
);

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  const audioSessionChannel = MethodChannel('com.ryanheise.audio_session');
  setUp(() {
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(audioSessionChannel, (call) async => null);
  });
  tearDown(() {
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(audioSessionChannel, null);
  });

  test('a file:// segment plays the private local file, never a network URL',
      () async {
    final player = _RecordingAudio();
    final handler = ProsodyPlayback(audioPlayer: player);
    await handler
        .replaceFeed([_localBriefing('/private/tmp/briefing.mp3')])
        .timeout(const Duration(seconds: 3));
    expect(player.filePaths, ['/private/tmp/briefing.mp3']);
    expect(player.urls, isEmpty);
    expect(handler.current?.id, 'resource-1');
    await handler.dispose().timeout(const Duration(seconds: 3));
  });

  test('an https segment still loads by URL (preserved behavior)', () async {
    final player = _RecordingAudio();
    final handler = ProsodyPlayback(audioPlayer: player);
    final briefing = Briefing(
      id: 'remote',
      renditionId: 'r',
      title: 'Remote',
      agent: 'Agent',
      status: 'ready',
      source: '',
      script: '',
      segments: [
        Segment(
          id: 'audio',
          kind: 'audio',
          media: Uri.parse('https://example.test/audio.mp3'),
          duration: const Duration(seconds: 8),
        ),
      ],
    );
    await handler
        .replaceFeed([briefing])
        .timeout(const Duration(seconds: 3));
    expect(player.urls, ['https://example.test/audio.mp3']);
    expect(player.filePaths, isEmpty);
    await handler.dispose().timeout(const Duration(seconds: 3));
  });

  test('an interruption that paused active playback resumes when it ends',
      () async {
    final player = _RecordingAudio();
    final handler = ProsodyPlayback(audioPlayer: player);
    await handler
        .replaceFeed([_localBriefing('/private/tmp/briefing.mp3')])
        .timeout(const Duration(seconds: 3));
    expect(handler.isPlaying, isTrue);
    final playsBefore = player.plays;
    handler.handleInterruption(
      AudioInterruptionEvent(true, AudioInterruptionType.pause),
    );
    await Future<void>.delayed(Duration.zero);
    expect(handler.isPlaying, isFalse);
    handler.handleInterruption(
      AudioInterruptionEvent(false, AudioInterruptionType.pause),
    );
    await Future<void>.delayed(Duration.zero);
    expect(player.plays, playsBefore + 1);
    expect(handler.isPlaying, isTrue);
    await handler.dispose().timeout(const Duration(seconds: 3));
  });

  test('a manual pause is not auto-resumed after an interruption', () async {
    final player = _RecordingAudio();
    final handler = ProsodyPlayback(audioPlayer: player);
    await handler
        .replaceFeed([_localBriefing('/private/tmp/briefing.mp3')])
        .timeout(const Duration(seconds: 3));
    await handler.pause().timeout(const Duration(seconds: 3));
    final playsBefore = player.plays;
    handler.handleInterruption(
      AudioInterruptionEvent(true, AudioInterruptionType.pause),
    );
    handler.handleInterruption(
      AudioInterruptionEvent(false, AudioInterruptionType.pause),
    );
    await Future<void>.delayed(Duration.zero);
    expect(player.plays, playsBefore);
    expect(handler.isPlaying, isFalse);
    await handler.dispose().timeout(const Duration(seconds: 3));
  });

  test('a manual pause during an interruption is not auto-resumed', () async {
    final player = _RecordingAudio();
    final handler = ProsodyPlayback(audioPlayer: player);
    await handler
        .replaceFeed([_localBriefing('/private/tmp/briefing.mp3')])
        .timeout(const Duration(seconds: 3));
    expect(handler.isPlaying, isTrue);
    // Interruption begins (pauses active playback, arms resume)...
    handler.handleInterruption(
      AudioInterruptionEvent(true, AudioInterruptionType.pause),
    );
    await Future<void>.delayed(Duration.zero);
    // ...but the person manually pauses during the interruption.
    await handler.pause().timeout(const Duration(seconds: 3));
    final playsBefore = player.plays;
    handler.handleInterruption(
      AudioInterruptionEvent(false, AudioInterruptionType.pause),
    );
    await Future<void>.delayed(Duration.zero);
    expect(player.plays, playsBefore);
    expect(handler.isPlaying, isFalse);
    await handler.dispose().timeout(const Duration(seconds: 3));
  });
}
