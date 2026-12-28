import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:crypto/crypto.dart' as crypto;

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:just_audio/just_audio.dart' as audio;
import 'package:prosody/data/briefings_api.dart';
import 'package:prosody/data/briefings_journal.dart';
import 'package:prosody/data/briefings_models.dart';
import 'package:prosody/data/briefings_session.dart';
import 'package:prosody/playback/handler.dart';
import 'package:prosody/ui/briefings_home.dart';

class _Audio extends Fake implements audio.AudioPlayer {
  final seeks = <Duration>[];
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
  Future<void> seek(Duration? position, {int? index}) async {
    if (position != null) seeks.add(position);
  }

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

/// In-memory store so the widget test does no real file IO inside the fake-async
/// pump zone (real IO would never complete under tester.pump).
class _MemoryStore implements BriefingsStore {
  final Map<String, List<BriefingEntry>> _entries = {};
  final Directory audioDir;
  int writes = 0;
  _MemoryStore(this.audioDir);
  @override
  Future<List<BriefingEntry>> syncInbox(
    String w,
    String p,
    List<BriefingEntry> items,
  ) async {
    final snapshot = mergeInbox(items, await load(w, p));
    _entries[_key(w, p)] = List.of(snapshot);
    return snapshot;
  }

  String _key(String w, String p) => '$w.$p';
  @override
  Future<List<BriefingEntry>> load(String w, String p) async =>
      List.of(_entries[_key(w, p)] ?? []);
  @override
  Future<void> add(String w, String p, BriefingEntry e) async {
    final list = _entries[_key(w, p)] ??= [];
    if (!list.any((x) => x.resourceId == e.resourceId)) list.insert(0, e);
  }

  @override
  Future<void> update(String w, String p, BriefingEntry e) async {
    final list = _entries[_key(w, p)] ?? [];
    final i = list.indexWhere((x) => x.resourceId == e.resourceId);
    if (i >= 0) list[i] = e;
  }

  @override
  Future<void> updatePublished(String w, String p, BriefingEntry e) async {
    final list = _entries[_key(w, p)] ?? [];
    final i = list.indexWhere((x) => x.resourceId == e.resourceId);
    if (i >= 0) {
      list[i] = list[i].copyWith(
        title: e.title,
        scriptPublishedAt: e.scriptPublishedAt,
        audioPublishedAt: e.audioPublishedAt,
        audioSha256: e.audioSha256,
        audioBytes: e.audioBytes,
        audioDurationMs: e.audioDurationMs,
      );
    }
  }

  @override
  Future<void> saveProgress(
    String w,
    String p,
    String id, {
    required String? renditionId,
    required int positionMs,
    required bool completed,
  }) async {
    final list = _entries[_key(w, p)] ?? [];
    final i = list.indexWhere((x) => x.resourceId == id);
    if (i >= 0) {
      list[i] = list[i].copyWith(positionMs: positionMs, completed: completed);
    }
  }

  @override
  File audioFile(String sha) => File('${audioDir.path}/$sha.mp3');
  @override
  Future<File> writeAudio(String sha, List<int> bytes) async {
    writes++;
    final f = audioFile(sha);
    await f.writeAsBytes(bytes, flush: true);
    return f;
  }

  @override
  Future<void> clearAudio() async {}
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  const bridge = MethodChannel('briefings-home-test');
  const audioSessionChannel = MethodChannel('com.ryanheise.audio_session');
  final origin = Uri.parse('https://api.prosody.example');
  const cookie = 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA';
  const resource = '01a28703-8817-72cb-b13e-50edfba285ca';
  final keychain = <String, Map<String, String>>{};
  late Directory root;
  late _MemoryStore journal;

  setUp(() async {
    keychain.clear();
    root = await Directory.systemTemp.createTemp('prosody-home-test');
    journal = _MemoryStore(root);
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(audioSessionChannel, (call) async => null);
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(bridge, (call) async {
          final args = (call.arguments as Map).cast<String, dynamic>();
          final binding = args['binding'] as String;
          if (call.method == 'read') return keychain[binding];
          if (call.method == 'write') {
            keychain[binding] = {
              'token': args['token'] as String,
              'expires': args['expires'] as String,
            };
          }
          if (call.method == 'delete') keychain.remove(binding);
          return null;
        });
  });
  tearDown(() async {
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(bridge, null);
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(audioSessionChannel, null);
    if (await root.exists()) await root.delete(recursive: true);
  });

  http.Response inbox([String? sha]) => http.Response(
    jsonEncode({
      'workspace_id': 'w',
      'person_id': 'p',
      'items': [
        if (sha != null)
          {
            'resource_id': resource,
            'title': 'Morning brief',
            'published_at': '2026-12-18T02:00:00Z',
            'audio_published_at': '2026-12-18T02:01:00Z',
            'audio_sha256': sha,
          },
      ],
    }),
    200,
  );

  http.Client router(
    Future<http.Response> Function(http.Request request) handle,
  ) => MockClient((request) async {
    switch (request.url.path) {
      case '/magic-link/confirm':
        return http.Response(
          '{"authenticated":true}',
          200,
          headers: {
            'set-cookie':
                '${BriefingsSession.sessionCookieName}=$cookie; Max-Age=43200',
          },
        );
      case '/briefings/session':
        return http.Response(
          '{"csrf":"csrf","workspace_id":"w","person_id":"p"}',
          200,
        );
      default:
        return handle(request);
    }
  });

  Future<BriefingsSession> signedIn(http.Client client) async {
    final session = BriefingsSession(origin, client: client, bridge: bridge);
    await session.confirmLink(
      'https://api.prosody.example/magic-link?challenge=01a28633-6a90-78b3-8cfe-ba9465f8dc65&token=t',
    );
    return session;
  }

  Widget app(
    BriefingsApi api,
    BriefingsSession session,
    ProsodyPlayback playback, {
    bool developer = false,
  }) => MaterialApp(
    home: BriefingsHome(
      developerCompose: developer,
      api: api,
      session: session,
      journal: journal,
      playback: playback,
      onSignOut: () async {},
    ),
  );

  /// Bounded frame pump: the home owns a periodic progress timer and animating
  /// refresh indicators, so pumpAndSettle would never settle. Advance a fixed
  /// number of frames to let the mocked async work complete.
  Future<void> settle(WidgetTester tester) async {
    for (var i = 0; i < 12; i++) {
      await tester.pump(const Duration(milliseconds: 100));
    }
  }

  testWidgets('feed swipes between briefs and opens Muse setup', (
    tester,
  ) async {
    final client = router((request) async {
      expect(request.url.path, '/briefings/inbox');
      final body = jsonDecode(inbox('a' * 64).body) as Map<String, dynamic>;
      final items = body['items'] as List;
      items.add({
        ...(items.first as Map<String, dynamic>),
        'resource_id': '01a28703-8817-72cb-b13e-50edfba285cb',
        'title': 'Evening brief',
        'published_at': '2026-12-17T02:00:00Z',
        'audio_published_at': '2026-12-17T02:01:00Z',
        'audio_sha256': 'b' * 64,
      });
      return http.Response(jsonEncode(body), 200);
    });
    final session = await signedIn(client);
    final api = BriefingsApi(origin, session, client: client);
    final playback = ProsodyPlayback(audioPlayer: _Audio());
    await tester.pumpWidget(app(api, session, playback));
    await settle(tester);
    expect(find.text('Morning brief'), findsOneWidget);
    await tester.drag(find.byType(PageView), const Offset(0, -450));
    await settle(tester);
    expect(find.text('Evening brief'), findsOneWidget);
    expect(playback.current, isNull);
    await tester.tap(find.byTooltip('Connect Muse'));
    await settle(tester);
    expect(find.text('Copy setup message'), findsOneWidget);
    await tester.pumpWidget(const SizedBox.shrink());
    await playback.dispose();
    api.close();
    session.close();
  });

  for (final action in ['Refresh', 'Sign out']) {
    testWidgets('delayed audio cannot play or cache after $action', (
      tester,
    ) async {
      final bytes = [1, 2, 3];
      final digest = crypto.sha256.convert(bytes).toString();
      final delayed = Completer<http.Response>();
      var downloading = false;
      final client = router((request) async {
        if (request.url.path == '/briefings/inbox') {
          return inbox(downloading ? null : digest);
        }
        if (request.url.path == '/signout') return http.Response('{}', 200);
        downloading = true;
        return delayed.future;
      });
      final session = await signedIn(client);
      final api = BriefingsApi(origin, session, client: client);
      final playback = ProsodyPlayback(audioPlayer: _Audio());
      await tester.pumpWidget(app(api, session, playback));
      await settle(tester);
      await tester.tap(find.text('Morning brief'));
      await settle(tester);
      expect(downloading, isTrue);
      await tester.tap(find.byTooltip(action));
      await settle(tester);
      delayed.complete(
        http.Response.bytes(
          bytes,
          200,
          headers: {
            'x-artifact-sha256': digest,
            'x-published-at': '2026-12-18T02:01:00Z',
            'content-type': 'audio/mpeg',
          },
        ),
      );
      await settle(tester);
      expect(journal.writes, 0);
      expect(playback.current, isNull);
      await playback.dispose();
      api.close();
      session.close();
    });
  }

  testWidgets(
    'an empty journal shows the truthful quiet state, no fabrication',
    (tester) async {
      final client = router((_) async => inbox());
      final session = await signedIn(client);
      final api = BriefingsApi(origin, session, client: client);
      final playback = ProsodyPlayback(audioPlayer: _Audio());
      await tester.pumpWidget(app(api, session, playback));
      await settle(tester);
      expect(find.text('Your inbox is empty'), findsOneWidget);
      expect(find.text('New briefing'), findsNothing);
      await playback.dispose();
      api.close();
      session.close();
    },
  );

  testWidgets('refresh discovers remote audio and removes withdrawn entries', (
    tester,
  ) async {
    var published = false;
    final client = router((request) async {
      expect(request.method, 'GET');
      expect(request.url.path, '/briefings/inbox');
      expect(request.url.hasQuery, isFalse);
      expect(request.followRedirects, isFalse);
      expect(
        request.headers['Cookie'],
        '${BriefingsSession.sessionCookieName}=$cookie',
      );
      return inbox(published ? 'a' * 64 : null);
    });
    final session = await signedIn(client);
    final api = BriefingsApi(origin, session, client: client);
    final playback = ProsodyPlayback(audioPlayer: _Audio());
    await tester.pumpWidget(app(api, session, playback));
    await settle(tester);
    published = true;
    await tester.tap(find.byTooltip('Refresh'));
    await settle(tester);
    expect(find.text('Morning brief'), findsOneWidget);
    expect(find.text('Ready to listen'), findsOneWidget);
    published = false;
    await tester.tap(find.byTooltip('Refresh'));
    await settle(tester);
    expect(find.text('Morning brief'), findsNothing);
    expect(await journal.load('w', 'p'), isEmpty);
    await playback.dispose();
    api.close();
    session.close();
  });

  testWidgets('a fresh phone can read a remotely published script', (
    tester,
  ) async {
    final client = router((request) async {
      final item = {
        'resource_id': resource,
        'title': 'Daily summary',
        'published_at': '2026-12-18T02:00:00Z',
      };
      if (request.url.path == '/briefings/inbox') {
        return http.Response(
          jsonEncode({
            'workspace_id': 'w',
            'person_id': 'p',
            'items': [item],
          }),
          200,
        );
      }
      expect(request.url.path, '/briefings/published');
      expect(request.url.queryParameters['resource'], resource);
      return http.Response(
        jsonEncode({
          ...item,
          'script': 'The latest update.',
          'version': 1,
          'manifest': {},
        }),
        200,
      );
    });
    final session = await signedIn(client);
    final api = BriefingsApi(origin, session, client: client);
    final playback = ProsodyPlayback(audioPlayer: _Audio());
    await tester.pumpWidget(app(api, session, playback));
    await settle(tester);
    await tester.tap(find.byTooltip('Read briefing'));
    await settle(tester);
    expect(find.text('The latest update.'), findsOneWidget);
    await playback.dispose();
    api.close();
    session.close();
  });

  testWidgets(
    'an inbox for another person is rejected without replacing local state',
    (tester) async {
      final client = router(
        (request) async => http.Response(
          '{"workspace_id":"w","person_id":"other","items":[]}',
          200,
        ),
      );
      final session = await signedIn(client);
      final api = BriefingsApi(origin, session, client: client);
      final playback = ProsodyPlayback(audioPlayer: _Audio());
      await journal.add(
        'w',
        'p',
        BriefingEntry(
          resourceId: resource,
          title: 'Previous',
          submittedAt: DateTime.utc(2026),
        ),
      );
      await tester.pumpWidget(app(api, session, playback));
      await settle(tester);
      expect(find.text('Sign in again'), findsOneWidget);
      expect(find.text('Previous'), findsNothing);
      expect((await journal.load('w', 'p')).single.title, 'Previous');
      await playback.dispose();
      api.close();
      session.close();
    },
  );

  testWidgets(
    'a published audio briefing is ready to listen and opens the player',
    (tester) async {
      // Seed a journaled, published, cached briefing. The cached file is written
      // synchronously: testWidgets bodies run in a fake-async zone where real
      // async file IO would never complete.
      final sha = 'f' * 64;
      journal.audioFile(sha).writeAsBytesSync(List.filled(64, 0));
      await journal.add(
        'w',
        'p',
        BriefingEntry(
          resourceId: resource,
          title: 'Morning brief',
          submittedAt: DateTime.utc(2026, 12, 18),
          scriptPublishedAt: DateTime.utc(2026, 12, 18, 2),
          audioPublishedAt: DateTime.utc(2026, 12, 18, 2, 1),
          audioSha256: sha,
          audioBytes: 64,
          audioDurationMs: 8000,
        ),
      );
      final client = router((request) async {
        if (request.url.path == '/briefings/inbox') return inbox(sha);
        if (request.url.path == '/briefings/published') {
          return http.Response(
            jsonEncode({
              'resource_id': resource,
              'title': 'Morning brief',
              'script': 'Spoken text.',
              'published_at': '2026-12-18T02:00:00Z',
              'version': 5,
              'manifest': {},
            }),
            200,
          );
        }
        if (request.url.path == '/briefings/audio/published') {
          return http.Response(
            '',
            200,
            headers: {
              'content-type': 'audio/mpeg',
              'x-artifact-sha256': sha,
              'x-published-at': '2026-12-18T02:01:00Z',
              'content-length': '64',
            },
          );
        }
        return http.Response('{}', 404);
      });
      final session = await signedIn(client);
      final api = BriefingsApi(origin, session, client: client);
      final playback = ProsodyPlayback(audioPlayer: _Audio());
      await tester.pumpWidget(app(api, session, playback));
      await settle(tester);
      expect(find.text('Morning brief'), findsOneWidget);
      expect(find.text('Ready to listen'), findsOneWidget);
      expect(find.text('Ready to listen'), findsOneWidget);
      await tester.tap(find.byIcon(Icons.play_circle_outline_rounded));
      await tester.pump();
      // Let the handler's audio_service stream futures settle in real time, then
      // advance frames for the player route transition.
      await tester.runAsync(
        () => Future<void>.delayed(const Duration(milliseconds: 300)),
      );
      await settle(tester);
      expect(find.text('Now playing'), findsOneWidget);
      await playback.dispose();
      api.close();
      session.close();
    },
  );

  testWidgets('developer submission does not fabricate a publication', (
    tester,
  ) async {
    var submitted = false;
    final client = router((request) async {
      if (request.url.path == '/briefings/inbox') return inbox();
      if (request.url.path == '/briefings/submit') {
        submitted = true;
        final body = jsonDecode(request.body) as Map<String, dynamic>;
        expect(body['title'], 'My brief');
        expect(request.headers['X-CSRF-Token'], 'csrf');
        return http.Response(
          '{"resource_id":"$resource","job_id":"job","workspace_id":"w"}',
          202,
        );
      }
      return http.Response('{}', 404);
    });
    final session = await signedIn(client);
    final api = BriefingsApi(origin, session, client: client);
    final playback = ProsodyPlayback(audioPlayer: _Audio());
    await tester.pumpWidget(app(api, session, playback, developer: true));
    await settle(tester);
    await tester.tap(find.text('New briefing'));
    await settle(tester);
    await tester.enterText(find.widgetWithText(TextField, 'Title'), 'My brief');
    await tester.enterText(
      find.widgetWithText(TextField, 'Text to brief'),
      'A source text to brief.',
    );
    await tester.tap(find.text('Submit briefing'));
    await settle(tester);
    expect(submitted, isTrue);
    expect(find.text('My brief'), findsNothing);
    expect(find.text('Preparing…'), findsNothing);
    final entries = await journal.load('w', 'p');
    expect(entries, isEmpty);
    await playback.dispose();
    api.close();
    session.close();
  });

  testWidgets(
    'refresh after listening preserves journaled progress (no clobber)',
    (tester) async {
      final sha = 'a' * 64;
      journal.audioFile(sha).writeAsBytesSync(List.filled(64, 0));
      await journal.add(
        'w',
        'p',
        BriefingEntry(
          resourceId: resource,
          title: 'Morning brief',
          submittedAt: DateTime.utc(2026, 12, 18),
          scriptPublishedAt: DateTime.utc(2026, 12, 18, 2),
          audioPublishedAt: DateTime.utc(2026, 12, 18, 2, 1),
          audioSha256: sha,
          audioBytes: 64,
          audioDurationMs: 8000,
        ),
      );
      final client = router((request) async {
        if (request.url.path == '/briefings/inbox') return inbox(sha);
        if (request.url.path == '/briefings/published') {
          return http.Response(
            jsonEncode({
              'resource_id': resource,
              'title': 'Morning brief',
              'script': 'Spoken text.',
              'published_at': '2026-12-18T02:00:00Z',
              'version': 5,
              'manifest': {},
            }),
            200,
          );
        }
        if (request.url.path == '/briefings/audio/published') {
          return http.Response(
            '',
            200,
            headers: {
              'content-type': 'audio/mpeg',
              'x-artifact-sha256': sha,
              'x-published-at': '2026-12-18T02:01:00Z',
              'content-length': '64',
            },
          );
        }
        return http.Response('{}', 404);
      });
      final session = await signedIn(client);
      final api = BriefingsApi(origin, session, client: client);
      final playback = ProsodyPlayback(audioPlayer: _Audio());
      await tester.pumpWidget(app(api, session, playback));
      await settle(tester);
      // Simulate the recorder persisting listening progress during playback.
      await journal.saveProgress(
        'w',
        'p',
        resource,
        renditionId: sha,
        positionMs: 4200,
        completed: false,
      );
      // A refresh must not clobber the persisted position.
      await tester.tap(find.byTooltip('Refresh'));
      await settle(tester);
      final entry = (await journal.load('w', 'p')).single;
      expect(entry.positionMs, 4200);
      await playback.dispose();
      api.close();
      session.close();
    },
  );

  testWidgets('play resumes from the freshest journaled position', (
    tester,
  ) async {
    final sha = 'b' * 64;
    journal.audioFile(sha).writeAsBytesSync(List.filled(64, 0));
    await journal.add(
      'w',
      'p',
      BriefingEntry(
        resourceId: resource,
        title: 'Morning brief',
        submittedAt: DateTime.utc(2026, 12, 18),
        scriptPublishedAt: DateTime.utc(2026, 12, 18, 2),
        audioPublishedAt: DateTime.utc(2026, 12, 18, 2, 1),
        audioSha256: sha,
        audioBytes: 64,
        audioDurationMs: 8000,
      ),
    );
    final client = router((request) async {
      if (request.url.path == '/briefings/inbox') return inbox(sha);
      if (request.url.path == '/briefings/published') {
        return http.Response(
          jsonEncode({
            'resource_id': resource,
            'title': 'Morning brief',
            'script': 'Spoken text.',
            'published_at': '2026-12-18T02:00:00Z',
            'version': 5,
            'manifest': {},
          }),
          200,
        );
      }
      if (request.url.path == '/briefings/audio/published') {
        return http.Response(
          '',
          200,
          headers: {
            'content-type': 'audio/mpeg',
            'x-artifact-sha256': sha,
            'x-published-at': '2026-12-18T02:01:00Z',
            'content-length': '64',
          },
        );
      }
      return http.Response('{}', 404);
    });
    final session = await signedIn(client);
    final api = BriefingsApi(origin, session, client: client);
    final player = _Audio();
    final playback = ProsodyPlayback(audioPlayer: player);
    await tester.pumpWidget(app(api, session, playback));
    await settle(tester);
    // The recorder persisted a position after the in-memory snapshot was loaded.
    await journal.saveProgress(
      'w',
      'p',
      resource,
      renditionId: sha,
      positionMs: 4200,
      completed: false,
    );
    await tester.tap(find.byIcon(Icons.play_circle_outline_rounded));
    await tester.pump();
    await tester.runAsync(
      () => Future<void>.delayed(const Duration(milliseconds: 300)),
    );
    await settle(tester);
    // Resume sought to the journaled 4200ms, not the stale in-memory 0.
    expect(player.seeks, contains(const Duration(milliseconds: 4200)));
    await playback.dispose();
    api.close();
    session.close();
  });
}
