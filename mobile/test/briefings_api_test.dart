import 'dart:convert';

import 'package:crypto/crypto.dart' as crypto;
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:prosody/data/briefings_api.dart';
import 'package:prosody/data/briefings_models.dart';
import 'package:prosody/data/briefings_session.dart';

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  const bridge = MethodChannel('briefings-api-test');
  final origin = Uri.parse('https://api.prosody.example');
  const cookie = 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA';
  const resource = '01a28703-8817-72cb-b13e-50edfba285ca';
  final keychain = <String, Map<String, String>>{};

  setUp(() {
    keychain.clear();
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
  tearDown(
    () => TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(bridge, null),
  );

  /// A signed-in session whose context route is served by [client].
  Future<BriefingsSession> signedIn(http.Client client) async {
    final session = BriefingsSession(origin, client: client, bridge: bridge);
    await session.confirmLink(
      'https://api.prosody.example/magic-link?challenge=01a28633-6a90-78b3-8cfe-ba9465f8dc65&token=t',
    );
    return session;
  }

  http.Client router(
    Future<http.Response> Function(http.Request request) handle,
  ) => MockClient((request) async {
    if (request.url.path == '/magic-link/confirm') {
      return http.Response(
        '{"authenticated":true}',
        200,
        headers: {
          'set-cookie':
              '${BriefingsSession.sessionCookieName}=$cookie; Max-Age=43200',
        },
      );
    }
    if (request.url.path == '/briefings/session') {
      return http.Response(
        '{"csrf":"csrf-token","workspace_id":"w","person_id":"p"}',
        200,
      );
    }
    return handle(request);
  });

  test('submit posts the exact intake body with cookie, CSRF and Origin',
      () async {
    http.Request? captured;
    final client = router((request) async {
      captured = request;
      return http.Response(
        '{"resource_id":"$resource","job_id":"job","workspace_id":"w"}',
        202,
      );
    });
    final session = await signedIn(client);
    final api = BriefingsApi(origin, session, client: client);
    final submission = await api.submit(
      const SubmissionIntent(title: 'Brief', source: 'Source text.'),
    );
    expect(submission.resourceId, resource);
    final body = jsonDecode(captured!.body) as Map<String, dynamic>;
    expect(captured!.url.path, '/briefings/submit');
    expect(captured!.headers['X-CSRF-Token'], 'csrf-token');
    expect(captured!.headers['Origin'], 'https://api.prosody.example');
    expect(
      captured!.headers['Cookie'],
      '${BriefingsSession.sessionCookieName}=$cookie',
    );
    expect(body['model'], 'openai/gpt-4o-mini');
    expect(body['prompt_price_micro_usd_per_million'], 150000);
    expect(body['audio']['model'], 'elevenlabs/eleven-turbo-v2');
    expect(captured!.followRedirects, isFalse);
    api.close();
    session.close();
  });

  test('publishedScript returns null on the uniform 404 unpublished truth',
      () async {
    final client = router((_) async => http.Response('{"error":"briefing.unpublished"}', 404));
    final session = await signedIn(client);
    final api = BriefingsApi(origin, session, client: client);
    expect(await api.publishedScript(resource), isNull);
    api.close();
    session.close();
  });

  test('publishedAudio verifies the served artifact SHA-256 against the bytes',
      () async {
    final bytes = utf8.encode('fake-mp3-bytes');
    final sha = crypto.sha256.convert(bytes).toString();
    final client = router((request) async {
      expect(request.url.path, '/briefings/audio/published');
      expect(request.url.queryParameters['resource'], resource);
      return http.Response.bytes(
        bytes,
        200,
        headers: {
          'content-type': 'audio/mpeg',
          'x-artifact-sha256': sha,
          'x-published-at': '2026-12-18T02:39:00Z',
        },
      );
    });
    final session = await signedIn(client);
    final api = BriefingsApi(origin, session, client: client);
    final audio = await api.publishedAudio(resource);
    expect(audio, isNotNull);
    expect(audio!.sha256, sha);
    expect(audio.bytes, bytes);
    api.close();
    session.close();
  });

  test('publishedAudio refuses bytes that do not match the declared hash',
      () async {
    final client = router((_) async => http.Response.bytes(
      utf8.encode('tampered'),
      200,
      headers: {
        'content-type': 'audio/mpeg',
        'x-artifact-sha256': 'b' * 64,
        'x-published-at': '2026-12-18T02:39:00Z',
      },
    ));
    final session = await signedIn(client);
    final api = BriefingsApi(origin, session, client: client);
    await expectLater(
      api.publishedAudio(resource),
      throwsA(isA<BriefingsApiFailure>()),
    );
    api.close();
    session.close();
  });

  test('publishedAudioMeta reads GET headers and cancels the body (route is GET-only)',
      () async {
    final client = router((request) async {
      // The live route does not serve HEAD; the app uses GET + header read.
      expect(request.method, 'GET');
      expect(request.url.path, '/briefings/audio/published');
      return http.Response('mp3-body-bytes', 200, headers: {
        'content-type': 'audio/mpeg',
        'x-artifact-sha256': 'c' * 64,
        'x-published-at': '2026-12-18T02:39:00Z',
        'content-length': '134208',
      });
    });
    final session = await signedIn(client);
    final api = BriefingsApi(origin, session, client: client);
    final meta = await api.publishedAudioMeta(resource);
    expect(meta!.sha256, 'c' * 64);
    expect(meta.bytes, 134208);
    api.close();
    session.close();
  });

  test('a denied submit surfaces a safe message, not the provider body',
      () async {
    final client = router((_) async => http.Response('secret stack', 500));
    final session = await signedIn(client);
    final api = BriefingsApi(origin, session, client: client);
    await expectLater(
      api.submit(const SubmissionIntent(title: 't', source: 's')),
      throwsA(
        isA<BriefingsApiFailure>().having(
          (e) => e.message,
          'message',
          isNot(contains('secret')),
        ),
      ),
    );
    api.close();
    session.close();
  });
}
