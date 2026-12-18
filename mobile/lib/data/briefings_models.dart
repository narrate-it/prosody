/// Application-owned models for the LIVE briefing operations lane
/// (`/briefings/*`, session + CSRF). These mirror `backend/host/operations.go`
/// and `backend/operations` exactly; they are not the `/prosody/v1` feed models.
library;

/// Explicit current catalog figures carried by the reviewed server-side
/// qualification (OPERATIONS-QUALIFICATION.md / qual-20261218). Prices are
/// integer micro-USD per million tokens; there is no guessed price. The app
/// submits these exact figures so the budgeted provider ledger can admit them.
class BriefingCatalog {
  final String textModel;
  final int maxTokens;
  final int promptTokens;
  final int textPromptPrice;
  final int textCompletionPrice;
  final String speechModel;
  final String voice;
  final int speechPromptTokens;
  final int speechMaxCompletionTokens;
  final int speechPromptPrice;
  final int speechCompletionPrice;
  const BriefingCatalog({
    this.textModel = 'openai/gpt-4o-mini',
    this.maxTokens = 400,
    this.promptTokens = 600,
    this.textPromptPrice = 150000,
    this.textCompletionPrice = 600000,
    this.speechModel = 'elevenlabs/eleven-turbo-v2',
    this.voice = '9BWtsMINqrJLrRacOk9x',
    this.speechPromptTokens = 2000,
    this.speechMaxCompletionTokens = 8000,
    this.speechPromptPrice = 30000000,
    this.speechCompletionPrice = 30000000,
  });
}

/// One human submit intent: a script rewrite plus an optional chained audio
/// synthesis. Source/instructions bounds match the server intake maxima.
class SubmissionIntent {
  final String title;
  final String source;
  final String instructions;
  final bool withAudio;
  const SubmissionIntent({
    required this.title,
    required this.source,
    this.instructions = '',
    this.withAudio = true,
  });

  /// A client-side convenience guard so an obvious refusal is visible before any
  /// network effect. These are approximate character bounds, NOT the server's
  /// exact byte limits (title ≤ 512 B, source ≤ 200000 B, instructions ≤ 16000 B
  /// plus a 256 KiB whole-body cap); the server remains the authority and may
  /// refuse multi-byte text that passes here.
  String? validate() {
    if (title.trim().isEmpty || title.runes.length > 200) {
      return 'Give the briefing a short title (1–200 characters).';
    }
    if (source.trim().isEmpty || source.length > 200000) {
      return 'Add the text to brief (1–200,000 characters).';
    }
    if (instructions.length > 16000) {
      return 'Instructions are limited to 16,000 characters.';
    }
    if (RegExp(r'[\x00-\x08\x0B\x0C\x0E-\x1F]').hasMatch(
      title + source + instructions,
    )) {
      return 'The text contains unsupported control characters.';
    }
    return null;
  }
}

/// The published script read (`GET /briefings/published`). Served only after the
/// publication transaction's known COMMIT; the manifest carries accounting.
class PublishedScript {
  final String resourceId;
  final String title;
  final String script;
  final DateTime publishedAt;
  final int version;
  final Map<String, dynamic> manifest;
  const PublishedScript({
    required this.resourceId,
    required this.title,
    required this.script,
    required this.publishedAt,
    required this.version,
    required this.manifest,
  });

  factory PublishedScript.fromJson(Map<String, dynamic> j) {
    final id = j['resource_id'], title = j['title'], script = j['script'];
    final published = j['published_at'], version = j['version'];
    final manifest = j['manifest'];
    final at = DateTime.tryParse(published is String ? published : '');
    if (id is! String ||
        id.isEmpty ||
        title is! String ||
        script is! String ||
        script.isEmpty ||
        at == null ||
        version is! int ||
        version < 1 ||
        manifest is! Map<String, dynamic>) {
      throw const FormatException('Invalid published briefing');
    }
    return PublishedScript(
      resourceId: id,
      title: title,
      script: script,
      publishedAt: at.toUtc(),
      version: version,
      manifest: Map.unmodifiable(manifest),
    );
  }
}

/// The private published audio (`GET /briefings/audio/published`): exact mp3
/// bytes bound to the artifact SHA-256 the server served. Never a public URL.
class PublishedAudio {
  final String resourceId;
  final List<int> bytes;
  final String sha256;
  final DateTime publishedAt;
  const PublishedAudio({
    required this.resourceId,
    required this.bytes,
    required this.sha256,
    required this.publishedAt,
  });
}

/// A locally journaled submission. The live operations surface has no list
/// route, so the app keeps the resource ids it submitted (per workspace/person)
/// and reads each published state from the server. Nothing here is fabricated:
/// an entry only becomes playable after a real published read.
class BriefingEntry {
  final String resourceId;
  final String title;
  final DateTime submittedAt;
  final bool withAudio;
  final DateTime? scriptPublishedAt;
  final DateTime? audioPublishedAt;
  final String? audioSha256;
  final int? audioBytes;
  final int? audioDurationMs;
  final int positionMs;
  final bool completed;
  const BriefingEntry({
    required this.resourceId,
    required this.title,
    required this.submittedAt,
    this.withAudio = true,
    this.scriptPublishedAt,
    this.audioPublishedAt,
    this.audioSha256,
    this.audioBytes,
    this.audioDurationMs,
    this.positionMs = 0,
    this.completed = false,
  });

  bool get scriptReady => scriptPublishedAt != null;
  bool get audioReady => audioPublishedAt != null && audioSha256 != null;
  bool get playable => audioReady;

  BriefingEntry copyWith({
    String? title,
    DateTime? scriptPublishedAt,
    DateTime? audioPublishedAt,
    String? audioSha256,
    int? audioBytes,
    int? audioDurationMs,
    int? positionMs,
    bool? completed,
  }) => BriefingEntry(
    resourceId: resourceId,
    title: title ?? this.title,
    submittedAt: submittedAt,
    withAudio: withAudio,
    scriptPublishedAt: scriptPublishedAt ?? this.scriptPublishedAt,
    audioPublishedAt: audioPublishedAt ?? this.audioPublishedAt,
    audioSha256: audioSha256 ?? this.audioSha256,
    audioBytes: audioBytes ?? this.audioBytes,
    audioDurationMs: audioDurationMs ?? this.audioDurationMs,
    positionMs: positionMs ?? this.positionMs,
    completed: completed ?? this.completed,
  );

  Map<String, dynamic> toJson() => {
    'resourceId': resourceId,
    'title': title,
    'submittedAt': submittedAt.toUtc().toIso8601String(),
    'withAudio': withAudio,
    if (scriptPublishedAt != null)
      'scriptPublishedAt': scriptPublishedAt!.toUtc().toIso8601String(),
    if (audioPublishedAt != null)
      'audioPublishedAt': audioPublishedAt!.toUtc().toIso8601String(),
    if (audioSha256 != null) 'audioSha256': audioSha256,
    if (audioBytes != null) 'audioBytes': audioBytes,
    if (audioDurationMs != null) 'audioDurationMs': audioDurationMs,
    'positionMs': positionMs,
    'completed': completed,
  };

  factory BriefingEntry.fromJson(Map<String, dynamic> j) {
    final id = j['resourceId'], title = j['title'], submitted = j['submittedAt'];
    final at = DateTime.tryParse(submitted is String ? submitted : '');
    if (id is! String ||
        id.isEmpty ||
        title is! String ||
        at == null ||
        j['withAudio'] is! bool ||
        j['positionMs'] is! int ||
        (j['positionMs'] as int) < 0 ||
        j['completed'] is! bool) {
      throw const FormatException('Invalid briefing journal entry');
    }
    DateTime? time(String key) {
      final value = j[key];
      if (value == null) return null;
      final parsed = value is String ? DateTime.tryParse(value) : null;
      if (parsed == null) throw const FormatException('Invalid journal time');
      return parsed.toUtc();
    }

    final sha = j['audioSha256'];
    if (sha != null && (sha is! String || !RegExp(r'^[0-9a-f]{64}$').hasMatch(sha))) {
      throw const FormatException('Invalid journal artifact hash');
    }
    final bytes = j['audioBytes'];
    if (bytes != null && (bytes is! int || bytes < 0)) {
      throw const FormatException('Invalid journal artifact size');
    }
    final duration = j['audioDurationMs'];
    if (duration != null && (duration is! int || duration <= 0)) {
      throw const FormatException('Invalid journal artifact duration');
    }
    return BriefingEntry(
      resourceId: id,
      title: title,
      submittedAt: at.toUtc(),
      withAudio: j['withAudio'] as bool,
      scriptPublishedAt: time('scriptPublishedAt'),
      audioPublishedAt: time('audioPublishedAt'),
      audioSha256: sha as String?,
      audioBytes: bytes as int?,
      audioDurationMs: duration as int?,
      positionMs: j['positionMs'] as int,
      completed: j['completed'] as bool,
    );
  }
}
