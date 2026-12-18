import 'dart:convert';

import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:prosody/data/briefings_session.dart';

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  const bridge = MethodChannel('briefings-session-test');
  final origin = Uri.parse('https://api.prosody.example');
  final now = DateTime.utc(2026, 12, 18, 12);
  const challenge = '01a28633-6a90-78b3-8cfe-ba9465f8dc65';
  const cookieValue = 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA'; // 43 chars
  final keychain = <String, Map<String, String>>{};

  setUp(() {
    keychain.clear();
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(bridge, (call) async {
      final args = (call.arguments as Map).cast<String, dynamic>();
      final binding = args['binding'] as String;
      switch (call.method) {
        case 'read':
          return keychain[binding];
        case 'write':
          keychain[binding] = {
            'token': args['token'] as String,
            'expires': args['expires'] as String,
          };
          return null;
        case 'delete':
          keychain.remove(binding);
          return null;
      }
      return null;
    });
  });
  tearDown(
    () => TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(bridge, null),
  );

  BriefingsSession session(http.Client client) => BriefingsSession(
    origin,
    client: client,
    bridge: bridge,
    now: () => now,
  );

  test('requestLink posts the email with Origin and retains the flow cookie',
      () async {
    final requests = <http.Request>[];
    final s = session(MockClient((request) async {
      requests.add(request);
      expect(request.url.path, '/magic-link');
      expect(request.headers['Origin'], 'https://api.prosody.example');
      expect(jsonDecode(request.body)['email'], 'person@example.test');
      return http.Response(
        '{"code":"identity.magic_link.accepted","message":"Request received.","request_id":"r"}',
        202,
        headers: {
          'set-cookie':
              '__Host-amos_magic_$challenge=flowtoken; Path=/; Secure; HttpOnly; Max-Age=1800',
        },
      );
    }));
    await s.requestLink('person@example.test');
    expect(requests.single.followRedirects, isFalse);
    s.close();
  });

  test('confirmLink validates the pasted link and persists the session cookie',
      () async {
    final s = session(MockClient((request) async {
      expect(request.url.path, '/magic-link/confirm');
      final body = jsonDecode(request.body) as Map<String, dynamic>;
      expect(body['challenge_id'], challenge);
      expect(body['token'], 'tok123');
      expect(body['confirm_different_device'], true);
      expect(request.headers['Origin'], 'https://api.prosody.example');
      return http.Response(
        '{"authenticated":true,"assurance":"aal1","csrf_token":"csrf"}',
        200,
        headers: {
          'set-cookie':
              '${BriefingsSession.sessionCookieName}=$cookieValue; Path=/; Secure; HttpOnly; Max-Age=43200',
        },
      );
    }));
    await s.confirmLink(
      'https://api.prosody.example/magic-link?challenge=$challenge&token=tok123',
    );
    expect(s.signedIn, isTrue);
    expect(s.cookie, cookieValue);
    expect(keychain[s.binding]?['token'], cookieValue);
    s.close();
  });

  test('confirmLink refuses a foreign-origin link without a network call',
      () async {
    var called = false;
    final s = session(MockClient((_) async {
      called = true;
      return http.Response('{}', 200);
    }));
    await expectLater(
      s.confirmLink('https://evil.example/magic-link?challenge=$challenge&token=t'),
      throwsA(isA<BriefingsSessionFailure>()),
    );
    expect(called, isFalse);
    expect(s.signedIn, isFalse);
    s.close();
  });

  test('restore validates a persisted cookie against the live session route',
      () async {
    final s = session(MockClient((request) async {
      expect(request.url.path, '/briefings/session');
      expect(
        request.headers['Cookie'],
        '${BriefingsSession.sessionCookieName}=$cookieValue',
      );
      return http.Response(
        '{"csrf":"c","workspace_id":"w","person_id":"p"}',
        200,
      );
    }));
    keychain[s.binding] = {
      'token': cookieValue,
      'expires': now.add(const Duration(hours: 12)).toIso8601String(),
    };
    expect(await s.restore(), isTrue);
    expect(s.cachedContext?.workspaceId, 'w');
    s.close();
  });

  test('restore clears a cookie the server denies with 401', () async {
    final s = session(MockClient((_) async => http.Response('{}', 401)));
    keychain[s.binding] = {
      'token': cookieValue,
      'expires': now.add(const Duration(hours: 12)).toIso8601String(),
    };
    expect(await s.restore(), isFalse);
    expect(keychain.containsKey(s.binding), isFalse);
    expect(s.signedIn, isFalse);
    s.close();
  });

  test('restore deletes an expired record without contacting the server',
      () async {
    var called = false;
    final s = session(MockClient((_) async {
      called = true;
      return http.Response('{}', 200);
    }));
    keychain[s.binding] = {
      'token': cookieValue,
      'expires': now.subtract(const Duration(hours: 1)).toIso8601String(),
    };
    expect(await s.restore(), isFalse);
    expect(called, isFalse);
    expect(keychain.containsKey(s.binding), isFalse);
    s.close();
  });

  test('signOut clears local access and revokes server side', () async {
    final paths = <String>[];
    final s = session(MockClient((request) async {
      paths.add(request.url.path);
      if (request.url.path == '/briefings/session') {
        return http.Response(
          '{"csrf":"c","workspace_id":"w","person_id":"p"}',
          200,
        );
      }
      expect(request.url.path, '/signout');
      expect(request.method, 'POST');
      expect(request.headers['X-CSRF-Token'], 'c');
      return http.Response('', 204);
    }));
    keychain[s.binding] = {
      'token': cookieValue,
      'expires': now.add(const Duration(hours: 12)).toIso8601String(),
    };
    await s.restore();
    await s.signOut();
    expect(s.signedIn, isFalse);
    expect(keychain.containsKey(s.binding), isFalse);
    expect(paths, contains('/signout'));
    s.close();
  });

  test('signOut revokes with the confirm CSRF even without a cached context',
      () async {
    String? signoutCsrf;
    final s = session(MockClient((request) async {
      if (request.url.path == '/magic-link/confirm') {
        return http.Response(
          '{"authenticated":true,"csrf_token":"confirm-csrf"}',
          200,
          headers: {
            'set-cookie':
                '${BriefingsSession.sessionCookieName}=$cookieValue; Max-Age=43200',
          },
        );
      }
      if (request.url.path == '/signout') {
        signoutCsrf = request.headers['X-CSRF-Token'];
        return http.Response('', 204);
      }
      // /briefings/session is unavailable; no cached context is established.
      return http.Response('{}', 503);
    }));
    await s.confirmLink(
      'https://api.prosody.example/magic-link?challenge=$challenge&token=tok',
    );
    expect(s.cachedContext, isNull);
    await s.signOut();
    expect(signoutCsrf, 'confirm-csrf');
    expect(s.signedIn, isFalse);
    s.close();
  });
}
