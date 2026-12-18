import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'briefings_models.dart';

/// The local briefing storage contract. The production implementation is a
/// private on-device journal; tests may substitute an in-memory store.
abstract interface class BriefingsStore {
  Future<List<BriefingEntry>> load(String workspace, String person);
  Future<void> add(String workspace, String person, BriefingEntry entry);
  Future<void> update(String workspace, String person, BriefingEntry entry);
  Future<void> updatePublished(String workspace, String person, BriefingEntry entry);
  Future<void> saveProgress(
    String workspace,
    String person,
    String resourceId, {
    required int positionMs,
    required bool completed,
  });
  File audioFile(String sha256);
  Future<File> writeAudio(String sha256, List<int> bytes);
  Future<void> clearAudio();
}

/// Local, per-workspace/person journal of submitted briefing resources and their
/// last observed published state + listening position. The live operations
/// surface exposes no list or progress route, so the app keeps the resource ids
/// it submitted and re-reads each published state from the server. This file is
/// private to the app container; it is never a fabricated feed and never leaves
/// the device. Cached audio bytes are private files named by their artifact hash
/// and are deleted on sign-out.
class BriefingsJournal implements BriefingsStore {
  final Directory root;
  BriefingsJournal(this.root);

  static const _maxEntries = 500;
  static const _maxFileBytes = 4 * 1024 * 1024;

  String _scope(String workspace, String person) =>
      '$workspace.$person'.replaceAll(RegExp(r'[^A-Za-z0-9.-]'), '_');

  File _file(String workspace, String person) =>
      File('${root.path}/briefings-${_scope(workspace, person)}.json');

  Directory get _audioDir => Directory('${root.path}/briefings-audio');

  // Mutations are load->modify->write; serialize them per journal file so a
  // background progress write and a foreground refresh cannot interleave and
  // drop a sample. Reads stay concurrent.
  final Map<String, Future<void>> _mutations = {};

  Future<void> _serialized(String scope, Future<void> Function() action) {
    final previous = _mutations[scope] ?? Future<void>.value();
    final next = previous.then((_) => action(), onError: (_) => action());
    _mutations[scope] = next.then<void>((_) {}, onError: (_) {});
    return next;
  }

  /// Reads the journal. A missing file is an empty journal; a corrupt file is a
  /// visible refusal (never silently dropped, never fabricated entries).
  @override
  Future<List<BriefingEntry>> load(String workspace, String person) async {
    final file = _file(workspace, person);
    if (!await file.exists()) return [];
    final length = await file.length();
    if (length > _maxFileBytes) {
      throw const FormatException('Briefing journal is too large');
    }
    final text = await file.readAsString();
    if (text.trim().isEmpty) return [];
    final value = jsonDecode(text);
    if (value is! Map<String, dynamic> || value['entries'] is! List) {
      throw const FormatException('Invalid briefing journal');
    }
    final entries = <BriefingEntry>[];
    final seen = <String>{};
    for (final raw in value['entries'] as List) {
      if (raw is! Map<String, dynamic>) {
        throw const FormatException('Invalid briefing journal entry');
      }
      final entry = BriefingEntry.fromJson(raw);
      if (!seen.add(entry.resourceId)) {
        throw const FormatException('Duplicate briefing journal entry');
      }
      entries.add(entry);
    }
    return entries;
  }

  Future<void> _write(
    String workspace,
    String person,
    List<BriefingEntry> entries,
  ) async {
    if (entries.length > _maxEntries) {
      throw const FormatException('Too many journaled briefings');
    }
    await root.create(recursive: true);
    final file = _file(workspace, person);
    final temp = File('${file.path}.tmp');
    final payload = jsonEncode({
      'version': 1,
      'entries': entries.map((e) => e.toJson()).toList(),
    });
    await temp.writeAsString(payload, flush: true);
    await temp.rename(file.path);
  }

  /// Appends a newly submitted resource (newest first). Idempotent by id.
  @override
  Future<void> add(String workspace, String person, BriefingEntry entry) {
    return _serialized(_scope(workspace, person), () async {
      final entries = await load(workspace, person);
      if (entries.any((e) => e.resourceId == entry.resourceId)) return;
      await _write(workspace, person, [entry, ...entries]);
    });
  }

  /// Replaces an entry's observed state by resource id.
  @override
  Future<void> update(String workspace, String person, BriefingEntry entry) {
    return _serialized(_scope(workspace, person), () async {
      final entries = await load(workspace, person);
      final index = entries.indexWhere((e) => e.resourceId == entry.resourceId);
      if (index < 0) return;
      entries[index] = entry;
      await _write(workspace, person, entries);
    });
  }

  /// Merges only the observed PUBLISHED fields onto the persisted record,
  /// preserving the locally persisted listening position/completion. A refresh
  /// must never clobber progress the recorder wrote since the last in-memory
  /// snapshot. Skips the write when nothing changed to narrow the race window.
  @override
  Future<void> updatePublished(
    String workspace,
    String person,
    BriefingEntry entry,
  ) {
    return _serialized(_scope(workspace, person), () async {
      final entries = await load(workspace, person);
      final index = entries.indexWhere((e) => e.resourceId == entry.resourceId);
      if (index < 0) return;
      final existing = entries[index];
      final merged = existing.copyWith(
        title: entry.title,
        scriptPublishedAt: entry.scriptPublishedAt,
        audioPublishedAt: entry.audioPublishedAt,
        audioSha256: entry.audioSha256,
        audioBytes: entry.audioBytes,
        audioDurationMs: entry.audioDurationMs,
      );
      if (_samePublished(existing, merged)) return;
      entries[index] = merged;
      await _write(workspace, person, entries);
    });
  }

  static bool _samePublished(BriefingEntry a, BriefingEntry b) =>
      a.title == b.title &&
      a.scriptPublishedAt == b.scriptPublishedAt &&
      a.audioPublishedAt == b.audioPublishedAt &&
      a.audioSha256 == b.audioSha256 &&
      a.audioBytes == b.audioBytes &&
      a.audioDurationMs == b.audioDurationMs;

  /// Persists listening position for one resource (local progress truth).
  @override
  Future<void> saveProgress(
    String workspace,
    String person,
    String resourceId, {
    required int positionMs,
    required bool completed,
  }) {
    return _serialized(_scope(workspace, person), () async {
      final entries = await load(workspace, person);
      final index = entries.indexWhere((e) => e.resourceId == resourceId);
      if (index < 0) return;
      entries[index] = entries[index].copyWith(
        positionMs: positionMs < 0 ? 0 : positionMs,
        completed: completed,
      );
      await _write(workspace, person, entries);
    });
  }

  @override
  File audioFile(String sha256) {
    if (!RegExp(r'^[0-9a-f]{64}$').hasMatch(sha256)) {
      throw ArgumentError('Invalid artifact hash');
    }
    return File('${_audioDir.path}/$sha256.mp3');
  }

  /// Writes private audio bytes atomically under their artifact hash.
  @override
  Future<File> writeAudio(String sha256, List<int> bytes) async {
    final file = audioFile(sha256);
    await _audioDir.create(recursive: true);
    if (await file.exists() && await file.length() == bytes.length) {
      return file;
    }
    final temp = File('${file.path}.tmp');
    await temp.writeAsBytes(bytes, flush: true);
    await temp.rename(file.path);
    return file;
  }

  /// Deletes all cached private audio (sign-out / access end). The journal of
  /// resource ids remains; audio is re-fetched with a fresh session credential.
  @override
  Future<void> clearAudio() async {
    if (await _audioDir.exists()) {
      await _audioDir.delete(recursive: true);
    }
  }
}
