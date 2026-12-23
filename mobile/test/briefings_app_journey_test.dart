import 'dart:convert';
import 'dart:io';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:just_audio/just_audio.dart' as audio;
import 'package:prosody/data/briefings_session.dart';
import 'package:prosody/main.dart' as app;
import 'package:prosody/playback/handler.dart';
import 'package:prosody/ui/briefings_home.dart';
import 'package:prosody/ui/briefings_signin.dart';

class _Audio extends Fake implements audio.AudioPlayer {
  @override
  Future<Duration?> setFilePath(
    String path, {
    Duration? initialPosition,
    bool preload = true,
    dynamic tag,
  }) async => const Duration(seconds: 8);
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

class _Playback extends ProsodyPlayback {
  _Playback() : super(audioPlayer: _Audio());
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  const bridge = MethodChannel('run.prosody/native_session');
  const pathChannel = MethodChannel('plugins.flutter.io/path_provider');
  const audioSessionChannel = MethodChannel('com.ryanheise.audio_session');
  const origin = 'https://api.example.invalid';
  const issuer = 'https://identity.example.invalid';
  const audience = '$origin/';
  const cookie = 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA';
  late Directory support;
  final keychain = <String, Map<String, String>>{};

  setUp(() async {
    support = await Directory.systemTemp.createTemp('prosody-app-journey');
    keychain.clear();
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(pathChannel, (call) async => support.path);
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
        .setMockMethodCallHandler(pathChannel, null);
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(audioSessionChannel, null);
    if (await support.exists()) await support.delete(recursive: true);
  });

  app.BriefingsApp configured(_Playback playback) =>
      app.BriefingsApp.fromReleaseInputs(
        playback: playback,
        origin: origin,
        issuer: issuer,
        audience: audience,
      );

  Future<void> settle(WidgetTester tester) async {
    for (var i = 0; i < 12; i++) {
      await tester.pump(const Duration(milliseconds: 100));
    }
  }

  testWidgets('default composition stays unavailable with no platform IO', (
    tester,
  ) async {
    await tester.pumpWidget(
      app.BriefingsApp.fromReleaseInputs(playback: _Playback()),
    );
    await settle(tester);
    expect(
      find.text('Sign-in is not available in this build.'),
      findsOneWidget,
    );
    expect(find.byType(BriefingsHome), findsNothing);
    expect(find.byType(BriefingsSignIn), findsNothing);
  });

  testWidgets('partial binding cannot enable sign-in', (tester) async {
    await tester.pumpWidget(
      app.BriefingsApp.fromReleaseInputs(
        playback: _Playback(),
        origin: origin,
        issuer: '',
        audience: audience,
      ),
    );
    await settle(tester);
    expect(
      find.text('Sign-in is not available in this build.'),
      findsOneWidget,
    );
    expect(find.byType(BriefingsSignIn), findsNothing);
  });

  testWidgets(
    'complete binding restores signed-out and shows email code sign-in',
    (tester) async {
      final widget = configured(_Playback());
      expect(widget.session, isA<BriefingsSession>());
      await tester.pumpWidget(widget);
      await settle(tester);
      expect(find.byType(BriefingsSignIn), findsOneWidget);
      expect(find.text('Welcome to Prosody'), findsOneWidget);
      expect(find.textContaining('create your account'), findsOneWidget);
      expect(find.text('Continue'), findsOneWidget);
      expect(find.byType(BriefingsHome), findsNothing);
    },
  );

  testWidgets('accepted email code sign-in opens the live operations home', (
    tester,
  ) async {
    final requests = <http.Request>[];
    final transport = MockClient((request) async {
      requests.add(request);
      expectSync(request.followRedirects, isFalse);
      switch (request.url.path) {
        case '/magic-link':
          expectSync(request.headers['Origin'], origin);
          return http.Response(
            '{"code":"identity.magic_link.accepted","message":"Request received.","request_id":"r"}',
            202,
            headers: {
              'set-cookie': '__Host-amos_magic_01a28633-6a90-78b3-8cfe-ba9465f8dc65=flow; Max-Age=1800',
            },
          );
        case '/magic-link/confirm':
          final body = jsonDecode(request.body) as Map<String, dynamic>;
          expectSync(
            body['challenge_id'],
            '01a28633-6a90-78b3-8cfe-ba9465f8dc65',
          );
          expectSync(body['code'], '012345');
          expectSync(body.containsKey('token'), isFalse);
          return http.Response(
            '{"authenticated":true,"assurance":"aal1","csrf_token":"c"}',
            200,
            headers: {
              'set-cookie':
                  '${BriefingsSession.sessionCookieName}=$cookie; Max-Age=43200',
            },
          );
        case '/briefings/inbox':
          return http.Response(
            '{"workspace_id":"w","person_id":"p","items":[]}',
            200,
          );
        case '/briefings/session':
          expectSync(
            request.headers['Cookie'],
            '${BriefingsSession.sessionCookieName}=$cookie',
          );
          return http.Response(
            '{"csrf":"c","workspace_id":"w","person_id":"p"}',
            200,
          );
        default:
          return http.Response('{}', 404);
      }
    });
    await http.runWithClient(() async {
      await tester.pumpWidget(configured(_Playback()));
      await settle(tester);
      expect(find.byType(BriefingsHome), findsNothing);
      await tester.enterText(
        find.widgetWithText(TextField, 'Account email'),
        'person@example.test',
      );
      await tester.ensureVisible(find.text('Continue'));
      await tester.tap(find.text('Continue'));
      await settle(tester);
      expect(find.text('Verification code'), findsOneWidget);
      expect(
        tester.widget<TextField>(find.byType(TextField)).autofillHints,
        contains(AutofillHints.oneTimeCode),
      );
      await tester.enterText(find.byType(TextField), '01234');
      expect(requests, hasLength(1));
      await tester.enterText(
        find.widgetWithText(TextField, 'Verification code'),
        '012345',
      );
      await settle(tester);
      await tester.runAsync(
        () => Future<void>.delayed(const Duration(milliseconds: 300)),
      );
      await settle(tester);
      await tester.runAsync(
        () => Future<void>.delayed(const Duration(milliseconds: 300)),
      );
      await settle(tester);
      expect(find.byType(BriefingsHome), findsOneWidget);
      expect(find.text('Your inbox is empty'), findsOneWidget);
      expect(
        requests.where((r) => r.url.path == '/magic-link/confirm'),
        hasLength(1),
      );
    }, () => transport);
  });

  testWidgets('a denied confirm stays signed out with a safe error', (
    tester,
  ) async {
    final transport = MockClient((request) async {
      if (request.url.path == '/magic-link') {
        return http.Response(
          '{"code":"identity.magic_link.accepted","message":"Request received.","request_id":"r"}',
          202,
          headers: {
            'set-cookie': '__Host-amos_magic_01a28633-6a90-78b3-8cfe-ba9465f8dc65=flow; Max-Age=1800',
          },
        );
      }
      if (request.url.path == '/magic-link/confirm') {
        return http.Response('PRIVATE refusal', 401);
      }
      return http.Response('{}', 404);
    });
    await http.runWithClient(() async {
      await tester.pumpWidget(configured(_Playback()));
      await settle(tester);
      await tester.enterText(
        find.widgetWithText(TextField, 'Account email'),
        'person@example.test',
      );
      await tester.ensureVisible(find.text('Continue'));
      await tester.tap(find.text('Continue'));
      await settle(tester);
      await tester.enterText(
        find.widgetWithText(TextField, 'Verification code'),
        '012345',
      );
      await settle(tester);
      expect(find.byType(BriefingsHome), findsNothing);
      expect(find.byType(BriefingsSignIn), findsOneWidget);
      expect(find.textContaining('PRIVATE'), findsNothing);
      expect(
        find.textContaining('expired or was already used'),
        findsOneWidget,
      );
    }, () => transport);
  });
}
