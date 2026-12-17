import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:just_audio/just_audio.dart' as audio;
import 'package:prosody/data/api.dart';
import 'package:prosody/playback/handler.dart';
import 'package:prosody/ui/feed.dart';

class _Session implements AccessSession {
  @override
  Future<String> accessToken() async => 'test-only';
  @override
  Future<void> signOut() async {}
}

class _Audio extends Fake implements audio.AudioPlayer {}

class _Playback extends ProsodyPlayback {
  _Playback() : super(audioPlayer: _Audio());
  @override
  Future<void> stop() async {
    location.value = const PlaybackLocation(0, 0);
  }

  @override
  Future<void> dispose() async {
    location.dispose();
    video.dispose();
    failure.dispose();
    discontinuity.dispose();
    completed.dispose();
  }
}

Future<void> _flush(WidgetTester tester, Future<void> Function() action) async {
  await tester.runAsync(() async {
    await action();
    await Future<void>.delayed(const Duration(milliseconds: 20));
  });
  await tester.pumpAndSettle();
}

void main() {
  const notLaunched = 'Briefings haven’t launched yet.';
  const explanation =
      'You’re signed in to your Prosody account. The briefing service isn’t live yet, so there’s nothing to listen to. Your briefings will appear here once it launches.';

  Future<void> run(
    WidgetTester tester,
    http.Response Function() directory,
    Future<void> Function() body,
  ) async {
    final playback = _Playback();
    final api = ProsodyApi(
      Uri.parse('https://api.prosody.chat'),
      _Session(),
      client: MockClient((request) async {
        if (request.url.path == '/prosody/v1/feeds') return directory();
        throw StateError('Unexpected test route');
      }),
    );
    try {
      await _flush(
        tester,
        () => tester.pumpWidget(
          MaterialApp(
            home: FeedScreen(api: api, playback: playback, onSignOut: () {}),
          ),
        ),
      );
      await body();
    } finally {
      await _flush(tester, () => tester.pumpWidget(const SizedBox.shrink()));
      api.close();
      await playback.dispose();
    }
  }

  testWidgets('404 directory states the truth without fabricating briefings', (
    tester,
  ) async {
    await run(
      tester,
      () => http.Response(
        jsonEncode({'code': 'route.not_found', 'message': 'route was not found'}),
        404,
      ),
      () async {
        expect(find.text(notLaunched), findsOneWidget);
        expect(find.text(explanation), findsOneWidget);
        expect(find.text('Your place is safe. Try loading this space again.'),
            findsNothing);
        expect(find.text('A little quiet, for now.'), findsNothing);
        expect(find.byType(PageView), findsNothing);
        expect(find.text('Refresh'), findsOneWidget);
      },
    );
  });

  testWidgets('other failures keep the ordinary retryable error', (
    tester,
  ) async {
    await run(
      tester,
      () => http.Response('unavailable', 500),
      () async {
        expect(find.text(notLaunched), findsNothing);
        expect(find.text(explanation), findsNothing);
        expect(find.text('Could not complete this request. Please try again.'),
            findsOneWidget);
        expect(find.text('Your place is safe. Try loading this space again.'),
            findsOneWidget);
        expect(find.byType(PageView), findsNothing);
      },
    );
  });

  testWidgets('authority denial keeps the session error, not the launch state', (
    tester,
  ) async {
    await run(
      tester,
      () => http.Response('denied', 401),
      () async {
        expect(find.text(notLaunched), findsNothing);
        expect(find.text(explanation), findsNothing);
        expect(find.text('Your session has expired. Sign in again.'),
            findsOneWidget);
        expect(find.byType(PageView), findsNothing);
      },
    );
  });

  testWidgets('success after a non-404 failure clears the stale error', (
    tester,
  ) async {
    var recovered = false;
    await run(
      tester,
      () => recovered
          ? http.Response(jsonEncode({'feeds': <Object>[]}), 200)
          : http.Response('unavailable', 500),
      () async {
        expect(find.text('Could not complete this request. Please try again.'),
            findsOneWidget);
        recovered = true;
        await _flush(tester, () => tester.tap(find.text('Refresh')));
        expect(find.text('A little quiet, for now.'), findsOneWidget);
        expect(find.text('Could not complete this request. Please try again.'),
            findsNothing);
        expect(find.text(notLaunched), findsNothing);
      },
    );
  });

  testWidgets('refresh clears the not-launched state when the service answers', (
    tester,
  ) async {
    var launched = false;
    await run(
      tester,
      () => launched
          ? http.Response(jsonEncode({'feeds': <Object>[]}), 200)
          : http.Response(jsonEncode({'code': 'route.not_found'}), 404),
      () async {
        expect(find.text(notLaunched), findsOneWidget);
        launched = true;
        await _flush(tester, () => tester.tap(find.text('Refresh')));
        expect(find.text(notLaunched), findsNothing);
        expect(find.text(explanation), findsNothing);
        expect(find.text('A little quiet, for now.'), findsOneWidget);
        expect(find.byType(PageView), findsNothing);
      },
    );
  });
}
