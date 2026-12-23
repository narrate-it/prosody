import 'dart:async';
import 'dart:convert';

import 'package:flutter/services.dart';
import 'package:http/http.dart' as http;

import 'bounded_body.dart';

/// The session context admitted by `GET /briefings/session`: a CSRF token bound
/// to the current native session plus the caller's personal workspace/person.
/// It grants no authority by itself; every unsafe request re-validates server
/// side. The app owns the meaning of workspace_id for its local journal.
class BriefingsContext {
  final String csrf;
  final String workspaceId;
  final String personId;
  const BriefingsContext({
    required this.csrf,
    required this.workspaceId,
    required this.personId,
  });

  factory BriefingsContext.fromJson(Map<String, dynamic> j) {
    final csrf = j['csrf'],
        workspace = j['workspace_id'],
        person = j['person_id'];
    if (csrf is! String ||
        csrf.isEmpty ||
        workspace is! String ||
        workspace.isEmpty ||
        person is! String ||
        person.isEmpty) {
      throw const FormatException('Invalid briefings session');
    }
    return BriefingsContext(
      csrf: csrf,
      workspaceId: workspace,
      personId: person,
    );
  }
}

class BriefingsSessionFailure implements Exception {
  final String message;
  const BriefingsSessionFailure(this.message);
  @override
  String toString() => message;
}

/// Cookie-session client for the LIVE briefing operations lane. The native
/// `/briefings/*` routes are `RequireSession` (native `__Host-amos_session`
/// cookie + CSRF + Origin), NOT Bearer. Sign-in is the native passwordless
/// email flow: confirm the code or associated link in-app so the
/// session cookie lands in THIS app's jar (a Safari tap would cookie Safari).
///
/// The opaque session cookie is persisted in a bounded Keychain slot named by
/// the exact origin binding, restored only after a live server validation, and
/// cleared on sign-out. No refresh, identity fabrication or cookie fallback.
class BriefingsSession {
  static const sessionCookieName = '__Host-amos_session';
  static const _flowCookiePrefix = '__Host-amos_magic_';
  static const _channel = MethodChannel('run.prosody/native_session');

  final Uri origin;
  final http.Client _client;
  final MethodChannel _bridge;
  final DateTime Function() _now;

  String? _cookie;
  DateTime? _expires;
  BriefingsContext? _context;
  String? _csrf;
  String? _flowCookie;
  String? _flowChallenge;
  DateTime? _flowExpires;
  bool _busy = false;

  BriefingsSession(
    this.origin, {
    http.Client? client,
    MethodChannel? bridge,
    DateTime Function()? now,
  }) : _client = client ?? http.Client(),
       _bridge = bridge ?? _channel,
       _now = now ?? DateTime.now {
    if (origin.scheme != 'https' ||
        origin.host.isEmpty ||
        origin.userInfo.isNotEmpty ||
        origin.hasQuery ||
        origin.hasFragment ||
        (origin.path.isNotEmpty && origin.path != '/')) {
      throw ArgumentError('Briefings origin must be a clean HTTPS origin');
    }
  }

  /// Keychain binding for this exact origin's cookie session (distinct from the
  /// PKCE native-session binding so the two never collide).
  String get binding => jsonEncode([origin.toString(), 'briefings.cookie.v1']);

  bool get signedIn =>
      _cookie != null && _expires != null && _expires!.isAfter(_now());
  String? get cookie => signedIn ? _cookie : null;
  BriefingsContext? get cachedContext => _context;

  Uri _url(String path, [Map<String, String>? query]) =>
      origin.replace(path: path, queryParameters: query);

  /// Extracts a named cookie value from a Set-Cookie header. Cookie values here
  /// are base64url (no comma/semicolon), so a targeted match is unambiguous.
  static String? _cookieValue(String? setCookie, String name) {
    if (setCookie == null) return null;
    final match = RegExp('(?:^|[,\\s])${RegExp.escape(name)}=([^;,\\s]+)')
        .firstMatch(setCookie);
    return match?.group(1);
  }

  static int? _maxAge(String? setCookie, String name) {
    if (setCookie == null) return null;
    // Find the attribute segment belonging to this cookie's Set-Cookie line.
    final segments = setCookie.split(RegExp(r',(?=\s*[\w-]+=)'));
    for (final segment in segments) {
      if (segment.trimLeft().startsWith('$name=')) {
        final match = RegExp(r'[Mm]ax-[Aa]ge=(\d+)').firstMatch(segment);
        if (match != null) return int.tryParse(match.group(1)!);
      }
    }
    return null;
  }

  Future<http.StreamedResponse> _send(
    String method,
    String path, {
    Map<String, String>? query,
    Object? body,
    bool cookie = false,
    String? csrf,
    String? ceremony,
    Duration timeout = const Duration(seconds: 30),
  }) async {
    final request = http.Request(method, _url(path, query))
      ..followRedirects = false
      ..headers['Accept'] = 'application/json'
      ..headers['Origin'] = origin.toString();
    if (ceremony != null) {
      request.headers['Cookie'] = '__Host-amos_passkey=$ceremony';
    } else if (cookie && _cookie != null) {
      request.headers['Cookie'] = '$sessionCookieName=$_cookie';
    } else if (path == '/magic-link/confirm' &&
        _flowCookie != null &&
        _flowChallenge != null) {
      request.headers['Cookie'] =
          '$_flowCookiePrefix$_flowChallenge=$_flowCookie';
    }
    if (csrf != null) request.headers['X-CSRF-Token'] = csrf;
    if (body != null) {
      request.headers['Content-Type'] = 'application/json';
      request.body = jsonEncode(body);
    }
    return _client.send(request).timeout(timeout);
  }

  void _discard(http.StreamedResponse response) {
    try {
      unawaited(
        response.stream
            .listen(null, onError: (Object _) {})
            .cancel()
            .catchError((Object _) {}),
      );
    } catch (_) {}
  }

  Future<Map<String, dynamic>> _json(http.StreamedResponse response) async {
    final bytes = await collectBoundedBody(
      response.stream,
      maxBytes: 256 * 1024,
      deadline: const Duration(seconds: 30),
    );
    if (bytes.isEmpty) return <String, dynamic>{};
    final value = jsonDecode(utf8.decode(bytes));
    if (value is! Map<String, dynamic>) {
      throw const FormatException('Expected an object');
    }
    return value;
  }

  /// Requests a sign-in code. New accounts require successful verification. The flow cookie is
  /// saved in a separate, expiring Keychain slot; it binds the later confirm to this app/browser.
  Future<void> requestLink(String email) async {
    final address = email.trim();
    if (address.isEmpty ||
        address.length > 254 ||
        !RegExp(r'^[^@\s]+@[^@\s]+\.[^@\s]+$').hasMatch(address)) {
      throw const BriefingsSessionFailure('Enter a valid email address.');
    }
    final response = await _send(
      'POST',
      '/magic-link',
      body: {'email': address, 'app_code': true, 'create_if_verified': true},
    );
    if (response.statusCode != 202) {
      _discard(response);
      throw BriefingsSessionFailure(switch (response.statusCode) {
        429 => 'Too many code requests. Please wait a moment and try again.',
        400 => 'That email address could not be used to sign in.',
        _ => 'Could not send a code. Please try again.',
      });
    }
    final setCookie = response.headers['set-cookie'];
    // Drain the bounded acknowledgement body; admission is proven by the 202
    // status plus the flow cookie, not by any body field.
    await _json(response);
    // The challenge id is embedded in the flow cookie name.
    final flowName = RegExp(_flowCookiePrefix + r'([0-9a-f-]{36})')
        .firstMatch(setCookie ?? '');
    final value = flowName == null
        ? null
        : _cookieValue(setCookie, '$_flowCookiePrefix${flowName.group(1)}');
    if (flowName == null || value == null || value.isEmpty) {
      throw const BriefingsSessionFailure(
        'Could not start sign-in. Please try again.',
      );
    }
    _flowChallenge = flowName.group(1);
    _flowCookie = value;
    final maxAge =
        _maxAge(setCookie, '$_flowCookiePrefix$_flowChallenge') ?? 1800;
    _flowExpires = _now().add(Duration(seconds: maxAge));
    await _bridge.invokeMethod<void>('write', {
      'binding': _pendingBinding,
      'token': jsonEncode([_flowChallenge, value]),
      'expires': _flowExpires!.toUtc().toIso8601String(),
    });
  }

  String get _pendingBinding => '$binding.pending';

  Future<void> confirmCode(String code) async {
    if (!RegExp(r'^[0-9]{6}$').hasMatch(code) ||
        _flowChallenge == null ||
        _flowCookie == null ||
        _flowExpires?.isAfter(_now()) != true) {
      throw const BriefingsSessionFailure('Request a new code and try again.');
    }
    await _confirm({'challenge_id': _flowChallenge, 'code': code});
  }

  Future<void> confirmLink(String pastedLink, {bool associated = false}) async {
    if (_busy) {
      throw const BriefingsSessionFailure('Sign-in already in progress.');
    }
    final uri = Uri.tryParse(pastedLink.trim());
    if (uri == null ||
        uri.scheme != 'https' ||
        uri.host != origin.host ||
        uri.port != origin.port ||
        uri.path != '/magic-link' ||
        (associated &&
            (uri.queryParametersAll['app']?.length != 1 ||
                uri.queryParameters['app'] != '1')) ||
        uri.hasFragment ||
        uri.userInfo.isNotEmpty ||
        uri.queryParametersAll['challenge']?.length != 1 ||
        uri.queryParametersAll['token']?.length != 1) {
      throw const BriefingsSessionFailure(
        'This sign-in link is invalid. Request a new code.',
      );
    }
    final challenge = uri.queryParameters['challenge']!;
    final token = uri.queryParameters['token']!;
    if (!RegExp(r'^[0-9a-f-]{36}$').hasMatch(challenge) || token.isEmpty) {
      throw const BriefingsSessionFailure('That sign-in link is not valid.');
    }
    if (associated) {
      if (_flowChallenge == null) {
        final saved = await _bridge.invokeMapMethod<String, dynamic>('read', {
          'binding': _pendingBinding,
        });
        if (saved != null) {
          final flow = jsonDecode(saved['token'] as String) as List;
          _flowChallenge = flow.first as String;
          _flowCookie = flow.last as String;
          _flowExpires = DateTime.tryParse(saved['expires'] as String);
        }
      }
      if (_flowChallenge != challenge ||
          _flowExpires?.isAfter(_now()) != true ||
          _flowCookie == null) {
        throw const BriefingsSessionFailure(
          'Request a new code on this device.',
        );
      }
    }
    if (_flowChallenge != null &&
        _flowChallenge != challenge &&
        _flowExpires != null &&
        _flowExpires!.isAfter(_now())) {
      throw const BriefingsSessionFailure(
        'This link is from a different sign-in request. Request a new link.',
      );
    }
    await _confirm({
      'challenge_id': challenge,
      'token': token,
      'confirm_different_device': !associated,
    });
  }

  Future<void> _confirm(Map<String, dynamic> proof) async {
    if (_busy) {
      throw const BriefingsSessionFailure('Sign-in already in progress.');
    }
    _busy = true;
    try {
      final response = await _send('POST', '/magic-link/confirm', body: proof);
      await _accept(response, code: proof.containsKey('code'));
    } finally {
      _busy = false;
    }
  }

  Future<void> signInWithPasskey() async {
    if (_busy) {
      throw const BriefingsSessionFailure('Sign-in already in progress.');
    }
    _busy = true;
    try {
      final begin = await _send('POST', '/passkeys/login/begin', body: {});
      final ceremony = _cookieValue(
        begin.headers['set-cookie'],
        '__Host-amos_passkey',
      );
      if (begin.statusCode != 200 ||
          ceremony == null ||
          !RegExp(r'^[A-Za-z0-9_-]{43}$').hasMatch(ceremony)) {
        _discard(begin);
        throw const BriefingsSessionFailure(
          'Passkey unavailable. Try an email code.',
        );
      }
      final options = (await _json(begin))['publicKey'] as Map;
      if (options['rpId'] != origin.host || options['challenge'] is! String) {
        throw const BriefingsSessionFailure('Invalid passkey request.');
      }
      final assertion = await _bridge.invokeMapMethod<String, dynamic>(
        'passkey',
        {'rp': origin.host, 'challenge': options['challenge']},
      );
      if (assertion == null) {
        throw const BriefingsSessionFailure('Passkey sign-in cancelled.');
      }
      await _accept(
        await _send(
          'POST',
          '/passkeys/login/finish',
          body: assertion,
          ceremony: ceremony,
        ),
        passkey: true,
      );
    } finally {
      _busy = false;
    }
  }

  Future<void> _accept(
    http.StreamedResponse response, {
    bool passkey = false,
    bool code = false,
  }) async {
    if (response.statusCode != 200) {
      _discard(response);
      throw BriefingsSessionFailure(switch (response.statusCode) {
        401 when code => 'That code is incorrect, expired or was already used. Try again or request a new code.',
        401 when passkey => 'Passkey unavailable. Try an email code.',
        401 =>
          'That sign-in link expired or was already used. Request a new one.',
        403 => 'Sign-in could not be confirmed on this device.',
        _ => 'Could not confirm sign-in. Please try again.',
      });
    }
    final setCookie = response.headers['set-cookie'];
    final value = _cookieValue(setCookie, sessionCookieName);
    final body = await _json(response);
    if (value == null ||
        !RegExp(r'^[A-Za-z0-9_-]{43}$').hasMatch(value) ||
        (passkey
            ? body['status'] != 'signed_in'
            : body['authenticated'] != true)) {
      throw const BriefingsSessionFailure('Sign-in was not confirmed.');
    }
    final maxAge = _maxAge(setCookie, sessionCookieName) ?? 43200;
    final expires = _now().add(Duration(seconds: maxAge));
    await _bridge.invokeMethod<void>('write', {
      'binding': binding,
      'token': value,
      'expires': expires.toUtc().toIso8601String(),
    });
    _cookie = value;
    _expires = expires;
    _context = null;
    // Retain the confirm CSRF so sign-out can revoke even if a later
    // /briefings/session read is unavailable.
    final csrf = body['csrf_token'];
    _csrf = csrf is String && csrf.isNotEmpty ? csrf : null;
    try {
      await cancelPending();
    } on PlatformException {
      // This session is already persisted. The server consumed the challenge.
    }
  }

  Future<void> cancelPending() async {
    await _bridge.invokeMethod<void>('delete', {'binding': _pendingBinding});
    _flowCookie = null;
    _flowChallenge = null;
    _flowExpires = null;
  }

  /// Restores a persisted cookie only after a live server validation. A 401 or
  /// expired record is cleared; transport failure leaves the record untouched.
  Future<bool> restore() async {
    if (_busy) {
      throw const BriefingsSessionFailure('Sign-in already in progress.');
    }
    _busy = true;
    try {
      _cookie = null;
      _expires = null;
      _context = null;
      final saved = await _bridge.invokeMapMethod<String, dynamic>('read', {
        'binding': binding,
      });
      if (saved == null) return false;
      final token = saved['token'];
      final expires = DateTime.tryParse(
        saved['expires'] is String ? saved['expires'] as String : '',
      );
      if (token is! String ||
          !RegExp(r'^[A-Za-z0-9_-]{43}$').hasMatch(token) ||
          expires == null ||
          !expires.isAfter(_now())) {
        await _clear();
        return false;
      }
      _cookie = token;
      _expires = expires;
      try {
        await context(refresh: true);
        return true;
      } on BriefingsSessionFailure catch (error) {
        // A definitive authority denial clears the record; a transport failure
        // keeps it so a later restore can retry without re-sign-in.
        if (error.message == _deniedMessage) {
          await _clear();
          return false;
        }
        _cookie = null;
        _expires = null;
        rethrow;
      }
    } finally {
      _busy = false;
    }
  }

  static const _deniedMessage = 'Your session has expired. Sign in again.';

  /// Reads (and caches) the current session context. A 401 is a definitive
  /// denial; other failures are retryable and never fabricate a context.
  Future<BriefingsContext> context({bool refresh = false}) async {
    final cached = _context;
    if (!refresh && cached != null && signedIn) return cached;
    if (!signedIn) {
      throw const BriefingsSessionFailure('Sign in to continue.');
    }
    final response = await _send('GET', '/briefings/session', cookie: true);
    if (response.statusCode == 401 || response.statusCode == 403) {
      _discard(response);
      throw const BriefingsSessionFailure(_deniedMessage);
    }
    if (response.statusCode != 200) {
      _discard(response);
      throw const BriefingsSessionFailure(
        'Could not reach your briefings. Please try again.',
      );
    }
    final value = BriefingsContext.fromJson(await _json(response));
    _context = value;
    _csrf = value.csrf;
    return value;
  }

  Future<void> _clear() async {
    _cookie = null;
    _expires = null;
    _context = null;
    _csrf = null;
    await _bridge.invokeMethod<void>('delete', {'binding': binding});
  }

  /// Ends local access immediately, then best-effort revokes server side. The
  /// local record is cleared first so a failed revoke cannot leave the app
  /// signed in; the cookie still expires server side within its own lifetime.
  Future<void> signOut() async {
    final token = _cookie;
    final csrf = _context?.csrf ?? _csrf;
    await _clear();
    _flowCookie = null;
    _flowChallenge = null;
    _flowExpires = null;
    if (token == null) return;
    try {
      final request = http.Request('POST', _url('/signout'))
        ..followRedirects = false
        ..headers['Origin'] = origin.toString()
        ..headers['Cookie'] = '$sessionCookieName=$token';
      if (csrf != null) request.headers['X-CSRF-Token'] = csrf;
      final response = await _client
          .send(request)
          .timeout(const Duration(seconds: 15));
      _discard(response);
    } catch (_) {
      // Local access is already ended; server revoke is best effort.
    }
  }

  void close() => _client.close();
}
