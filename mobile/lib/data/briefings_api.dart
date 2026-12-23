import 'dart:async';
import 'dart:convert';

import 'package:crypto/crypto.dart' as crypto;
import 'package:http/http.dart' as http;

import 'bounded_body.dart';
import 'briefings_models.dart';
import 'briefings_session.dart';

class BriefingsApiFailure implements Exception {
  final int status;
  final String message;
  const BriefingsApiFailure(this.status, this.message);
  @override
  String toString() => message;
}

/// The submitted job acknowledgement (`202`). The resource id is what the app
/// journals and later reads; the job id is the sole-worker dispatch identity.
class Submission {
  final String resourceId;
  final String jobId;
  const Submission(this.resourceId, this.jobId);
}

/// Client for the LIVE session-protected briefing operations. Every request
/// carries the native session cookie; unsafe requests also carry the current
/// CSRF token and Origin. Reads of unpublished resources return null (the
/// server's uniform `unpublished` truth), never a fabricated briefing.
class BriefingsApi {
  /// The qualified audio artifact is ~134 KB; a 10-minute mp3 at 128 kbps is
  /// ~9.6 MB. 32 MiB admits any admissible artifact with headroom and refuses
  /// an unbounded body.
  static const maxAudioBytes = 32 * 1024 * 1024;

  final Uri origin;
  final BriefingsSession session;
  final http.Client _client;

  BriefingsApi(this.origin, this.session, {http.Client? client})
    : _client = client ?? http.Client() {
    if (origin.scheme != 'https' ||
        origin.host.isEmpty ||
        origin.userInfo.isNotEmpty ||
        origin.hasQuery ||
        origin.hasFragment ||
        (origin.path.isNotEmpty && origin.path != '/')) {
      throw ArgumentError('Briefings origin must be a clean HTTPS origin');
    }
  }

  Uri _url(String path, [Map<String, String>? query]) =>
      origin.replace(path: path, queryParameters: query);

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

  Never _denied(int status) =>
      throw BriefingsApiFailure(status, switch (status) {
        401 => 'Your session has expired. Sign in again.',
        403 => 'You no longer have access to this space.',
        429 => 'Please wait a moment and try again.',
        _ => 'Could not complete this request. Please try again.',
      });

  Future<Map<String, dynamic>> _json(http.StreamedResponse response) async {
    final bytes = await collectBoundedBody(
      response.stream,
      maxBytes: 8 * 1024 * 1024,
      deadline: const Duration(seconds: 30),
    );
    if (bytes.isEmpty) return <String, dynamic>{};
    final value = jsonDecode(utf8.decode(bytes));
    if (value is! Map<String, dynamic>) {
      throw const FormatException('Expected an object');
    }
    return value;
  }

  /// Submits a script rewrite (plus optional chained audio). A refusal is a
  /// visible 400; there is no automatic retry of an uncertain mutation.
  Future<Submission> submit(
    SubmissionIntent intent, {
    BriefingCatalog catalog = const BriefingCatalog(),
  }) async {
    final invalid = intent.validate();
    if (invalid != null) throw BriefingsApiFailure(0, invalid);
    final context = await session.context();
    final body = <String, dynamic>{
      'title': intent.title.trim(),
      'source': intent.source,
      'instructions': intent.instructions,
      'model': catalog.textModel,
      'max_tokens': catalog.maxTokens,
      'prompt_tokens': catalog.promptTokens,
      'prompt_price_micro_usd_per_million': catalog.textPromptPrice,
      'completion_price_micro_usd_per_million': catalog.textCompletionPrice,
      if (intent.withAudio)
        'audio': {
          'model': catalog.speechModel,
          'voice': catalog.voice,
          'prompt_tokens': catalog.speechPromptTokens,
          'max_completion_tokens': catalog.speechMaxCompletionTokens,
          'prompt_price_micro_usd_per_million': catalog.speechPromptPrice,
          'completion_price_micro_usd_per_million':
              catalog.speechCompletionPrice,
        },
    };
    final request = http.Request('POST', _url('/briefings/submit'))
      ..followRedirects = false
      ..headers.addAll({
        'Accept': 'application/json',
        'Content-Type': 'application/json',
        'Origin': origin.toString(),
        'Cookie': '${BriefingsSession.sessionCookieName}=${session.cookie}',
        'X-CSRF-Token': context.csrf,
      })
      ..body = jsonEncode(body);
    final response = await _client
        .send(request)
        .timeout(const Duration(seconds: 30));
    if (response.statusCode != 202) {
      final status = response.statusCode;
      _discard(response);
      if (status == 400) {
        throw const BriefingsApiFailure(
          400,
          'The briefing was refused. Check the text and try again.',
        );
      }
      _denied(status);
    }
    final value = await _json(response);
    final resource = value['resource_id'], job = value['job_id'];
    if (resource is! String ||
        resource.isEmpty ||
        job is! String ||
        job.isEmpty) {
      throw const FormatException('Invalid submission acknowledgement');
    }
    return Submission(resource, job);
  }

  Future<List<BriefingEntry>> inbox(BriefingsContext scope) async {
    final response = await _read('GET', '/briefings/inbox', null);
    if (response.statusCode != 200) {
      _discard(response);
      _denied(response.statusCode);
    }
    final body = await _json(response);
    if (body['workspace_id'] != scope.workspaceId ||
        body['person_id'] != scope.personId) {
      _denied(403);
    }
    final items = body['items'];
    if (items is! List || items.length > 500) {
      throw const FormatException('Invalid inbox');
    }
    final seen = <String>{};
    final result = <BriefingEntry>[];
    for (final item in items) {
      if (item is! Map<String, dynamic>) {
        throw const FormatException('Invalid inbox item');
      }
      final id = item['resource_id'], title = item['title'];
      final published = DateTime.tryParse(item['published_at'] as String);
      final sha = item['audio_sha256'];
      final stamp = item['audio_published_at'];
      final audio = stamp == null ? null : DateTime.tryParse(stamp as String);
      if (id is! String ||
          !RegExp(r'^[0-9a-f-]{36}$').hasMatch(id) ||
          !seen.add(id) ||
          title is! String ||
          published == null ||
          !published.isUtc ||
          (sha == null) != (stamp == null) ||
          (sha != null &&
              (sha is! String ||
                  !RegExp(r'^[0-9a-f]{64}$').hasMatch(sha) ||
                  audio == null ||
                  !audio.isUtc))) {
        throw const FormatException('Invalid inbox metadata');
      }
      result.add(
        BriefingEntry(
          resourceId: id,
          title: title,
          submittedAt: published,
          scriptPublishedAt: published,
          withAudio: audio != null,
          audioPublishedAt: audio,
          audioSha256: sha as String?,
        ),
      );
    }
    return result;
  }

  /// Reads the published script, or null when the server reports it unpublished
  /// (404). Other failures are retryable errors, never an empty fabrication.
  Future<PublishedScript?> publishedScript(String resourceId) async {
    final response = await _get('/briefings/published', resourceId);
    if (response.statusCode == 404) {
      _discard(response);
      return null;
    }
    if (response.statusCode != 200) {
      final status = response.statusCode;
      _discard(response);
      _denied(status);
    }
    return PublishedScript.fromJson(await _json(response));
  }

  /// Fetches the private published mp3 with the session credential, verifies the
  /// served artifact SHA-256 against the exact bytes, and returns them. Null when
  /// unpublished (404). The bytes never become a public URL.
  Future<PublishedAudio?> publishedAudio(String resourceId) async {
    final response = await _get('/briefings/audio/published', resourceId);
    if (response.statusCode == 404) {
      _discard(response);
      return null;
    }
    if (response.statusCode != 200) {
      final status = response.statusCode;
      _discard(response);
      _denied(status);
    }
    final contentType = response.headers['content-type'] ?? '';
    if (!contentType.toLowerCase().contains('audio/mpeg')) {
      _discard(response);
      throw const BriefingsApiFailure(0, 'The audio format was not admitted.');
    }
    final declaredSha = response.headers['x-artifact-sha256'];
    final publishedHeader = response.headers['x-published-at'];
    final publishedAt = DateTime.tryParse(publishedHeader ?? '');
    if (declaredSha == null ||
        !RegExp(r'^[0-9a-f]{64}$').hasMatch(declaredSha) ||
        publishedAt == null) {
      _discard(response);
      throw const BriefingsApiFailure(0, 'The audio artifact was not bound.');
    }
    final List<int> bytes;
    try {
      bytes = await collectBoundedBody(
        response.stream,
        maxBytes: maxAudioBytes,
        deadline: const Duration(seconds: 60),
      );
    } on BodyTooLarge {
      throw const BriefingsApiFailure(0, 'The audio is too large to buffer.');
    }
    if (bytes.isEmpty) {
      throw const BriefingsApiFailure(0, 'The audio artifact was empty.');
    }
    final actualSha = crypto.sha256.convert(bytes).toString();
    if (actualSha != declaredSha) {
      throw const BriefingsApiFailure(
        0,
        'The audio did not match its published artifact. Try again.',
      );
    }
    return PublishedAudio(
      resourceId: resourceId,
      bytes: bytes,
      sha256: actualSha,
      publishedAt: publishedAt.toUtc(),
    );
  }

  /// Cheaply observes whether audio is published. The live route is GET-only
  /// (a HEAD request is not routed and returns 404), so this issues a GET, reads
  /// the artifact headers, and cancels the body WITHOUT downloading the mp3.
  /// Returns the artifact hash + published instant, or null when unpublished.
  Future<({String sha256, DateTime publishedAt, int bytes})?>
  publishedAudioMeta(String resourceId) async {
    final response = await _get('/briefings/audio/published', resourceId);
    if (response.statusCode == 404) {
      _discard(response);
      return null;
    }
    if (response.statusCode != 200) {
      final status = response.statusCode;
      _discard(response);
      _denied(status);
    }
    final sha = response.headers['x-artifact-sha256'];
    final at = DateTime.tryParse(response.headers['x-published-at'] ?? '');
    final length = int.tryParse(response.headers['content-length'] ?? '');
    // Cancel the body stream immediately; only the headers are needed here.
    _discard(response);
    if (sha == null || !RegExp(r'^[0-9a-f]{64}$').hasMatch(sha) || at == null) {
      throw const BriefingsApiFailure(0, 'The audio artifact was not bound.');
    }
    return (sha256: sha, publishedAt: at.toUtc(), bytes: length ?? 0);
  }

  Future<http.StreamedResponse> _get(String path, String resourceId) =>
      _read('GET', path, resourceId);

  Future<http.StreamedResponse> _read(
    String method,
    String path,
    String? resourceId,
  ) async {
    if (resourceId != null &&
        !RegExp(r'^[0-9a-f-]{36}$').hasMatch(resourceId)) {
      throw ArgumentError('Invalid briefing resource id');
    }
    final cookie = session.cookie;
    if (cookie == null) {
      throw const BriefingsApiFailure(
        401,
        'Your session has expired. Sign in again.',
      );
    }
    final request =
        http.Request(
            method,
            _url(path, resourceId == null ? null : {'resource': resourceId}),
          )
          ..followRedirects = false
          ..headers.addAll({
            'Accept': 'application/json',
            'Origin': origin.toString(),
            'Cookie': '${BriefingsSession.sessionCookieName}=$cookie',
          });
    return _client.send(request).timeout(const Duration(seconds: 60));
  }

  void close() => _client.close();
}
