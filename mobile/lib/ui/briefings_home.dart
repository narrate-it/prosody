import 'dart:async';
import 'dart:io';

import 'package:flutter/material.dart';
import 'package:just_audio/just_audio.dart' as audio;

import '../data/briefings_api.dart';
import '../data/briefings_journal.dart';
import '../data/briefings_models.dart';
import '../data/briefings_session.dart';
import '../data/models.dart';
import '../playback/handler.dart';
import '../playback/local_progress.dart';
import 'briefings_compose.dart';
import 'briefings_player.dart';
import 'theme.dart';

/// The signed-in home for the LIVE operations lane. It lists the briefings this
/// person submitted (local journal), reads each one's real published state from
/// the server, and plays the private mp3 through the shared playback handler.
/// Empty/error states are truthful: nothing is fabricated, and an unpublished
/// briefing is shown as preparing, never as playable content.
class BriefingsHome extends StatefulWidget {
  final BriefingsApi api;
  final BriefingsSession session;
  final BriefingsStore journal;
  final ProsodyPlayback playback;
  final Future<void> Function() onSignOut;
  const BriefingsHome({
    super.key,
    required this.api,
    required this.session,
    required this.journal,
    required this.playback,
    required this.onSignOut,
  });
  @override
  State<BriefingsHome> createState() => _BriefingsHomeState();
}

class _BriefingsHomeState extends State<BriefingsHome> {
  BriefingsContext? _context;
  List<BriefingEntry> _entries = [];
  final Map<String, String> _scripts = {};
  final Map<String, Briefing> _playable = {};
  LocalProgressRecorder? _progress;
  bool _loading = true, _refreshing = false, _signingOut = false;
  String? _error;
  bool _denied = false;
  int _revision = 0;

  @override
  void initState() {
    super.initState();
    unawaited(_initialize());
  }

  Future<void> _initialize() async {
    final revision = _revision;
    try {
      final context = await widget.session.context(refresh: true);
      if (!mounted || revision != _revision) return;
      final entries = await widget.journal.load(
        context.workspaceId,
        context.personId,
      );
      if (!mounted || revision != _revision) return;
      setState(() {
        _context = context;
        _entries = entries;
        _error = null;
        _denied = false;
      });
      _progress = LocalProgressRecorder(
        widget.journal,
        context.workspaceId,
        context.personId,
        widget.playback,
      );
      await _refresh();
    } on BriefingsSessionFailure catch (failure) {
      if (mounted && revision == _revision) {
        setState(() {
          _loading = false;
          _error = failure.message;
        });
      }
    } catch (_) {
      if (mounted && revision == _revision) {
        setState(() {
          _loading = false;
          _error = 'Could not load your briefings. Please try again.';
        });
      }
    }
  }

  Future<void> _refresh() async {
    final context = _context;
    if (context == null || _refreshing) return;
    final revision = _revision;
    setState(() => _refreshing = true);
    try {
      // Source progress from the journal (the recorder may have written since
      // the last in-memory snapshot) so a refresh never clobbers listening
      // position. Only unpublished entries hit the network: an already-published
      // script/audio is not re-read, bounding the refresh fan-out.
      final persisted = await widget.journal.load(
        context.workspaceId,
        context.personId,
      );
      if (!mounted || revision != _revision) return;
      final byId = {for (final e in persisted) e.resourceId: e};
      final updated = <BriefingEntry>[];
      for (final entry in _entries) {
        var next = byId[entry.resourceId] ?? entry;
        if (!next.scriptReady) {
          final script = await widget.api.publishedScript(entry.resourceId);
          if (!mounted || revision != _revision) return;
          if (script != null) {
            _scripts[entry.resourceId] = script.script;
            next = next.copyWith(
              title: script.title,
              scriptPublishedAt: script.publishedAt,
            );
          }
        }
        if (next.withAudio && !next.audioReady) {
          final meta = await widget.api.publishedAudioMeta(entry.resourceId);
          if (!mounted || revision != _revision) return;
          if (meta != null) {
            next = next.copyWith(
              audioPublishedAt: meta.publishedAt,
              audioSha256: meta.sha256,
              audioBytes: meta.bytes,
            );
          }
        }
        // Persist only the published fields; the journal keeps its own progress.
        await widget.journal.updatePublished(
          context.workspaceId,
          context.personId,
          next,
        );
        if (!mounted || revision != _revision) return;
        updated.add(next);
      }
      if (!mounted || revision != _revision) return;
      setState(() {
        _entries = updated;
        _error = null;
        _denied = false;
        _loading = false;
      });
      _rebuildCachedPlayable();
    } on BriefingsApiFailure catch (failure) {
      if (mounted && revision == _revision) {
        setState(() {
          _loading = false;
          _refreshing = false;
          _denied = failure.status == 401 || failure.status == 403;
          _error = failure.message;
        });
      }
    } catch (_) {
      if (mounted && revision == _revision) {
        setState(() {
          _loading = false;
          _refreshing = false;
          _error = 'Could not refresh your briefings. Please try again.';
        });
      }
    } finally {
      if (mounted && revision == _revision) {
        setState(() => _refreshing = false);
      }
    }
  }

  void _rebuildCachedPlayable() {
    for (final entry in _entries) {
      if (!entry.playable || entry.audioDurationMs == null) continue;
      final file = widget.journal.audioFile(entry.audioSha256!);
      if (!file.existsSync()) continue;
      _playable[entry.resourceId] = _briefing(entry, file, entry.audioDurationMs!);
    }
  }

  Briefing _briefing(BriefingEntry entry, File file, int durationMs) => Briefing(
    id: entry.resourceId,
    renditionId: entry.audioSha256!,
    title: entry.title,
    agent: 'Prosody',
    status: 'ready',
    source: '',
    script: _scripts[entry.resourceId] ?? '',
    segments: [
      Segment(
        id: 'audio',
        kind: 'audio',
        media: Uri.file(file.path),
        duration: Duration(milliseconds: durationMs),
      ),
    ],
  );

  /// Ensures the private audio is fetched (with the session credential), hash
  /// verified, cached and duration-probed, then returns its playable briefing.
  Future<Briefing?> _ensurePlayable(BriefingEntry entry) async {
    final existing = _playable[entry.resourceId];
    if (existing != null) return existing;
    if (!entry.playable) return null;
    final file = widget.journal.audioFile(entry.audioSha256!);
    int? durationMs = entry.audioDurationMs;
    if (!await file.exists() || durationMs == null) {
      final published = await widget.api.publishedAudio(entry.resourceId);
      if (published == null) return null;
      final written = await widget.journal.writeAudio(
        published.sha256,
        published.bytes,
      );
      durationMs = await _probeDuration(written);
      if (durationMs == null || durationMs <= 0) return null;
      final updated = entry.copyWith(
        audioSha256: published.sha256,
        audioBytes: published.bytes.length,
        audioDurationMs: durationMs,
        audioPublishedAt: published.publishedAt,
      );
      final context = _context;
      if (context != null) {
        await widget.journal.updatePublished(
          context.workspaceId,
          context.personId,
          updated,
        );
      }
      if (mounted) {
        setState(() {
          final index = _entries.indexWhere(
            (e) => e.resourceId == entry.resourceId,
          );
          if (index >= 0) _entries[index] = updated;
        });
      }
      final briefing = _briefing(updated, written, durationMs);
      _playable[entry.resourceId] = briefing;
      return briefing;
    }
    final briefing = _briefing(entry, file, durationMs);
    _playable[entry.resourceId] = briefing;
    return briefing;
  }

  Future<int?> _probeDuration(File file) async {
    final probe = audio.AudioPlayer();
    try {
      final duration = await probe
          .setFilePath(file.path)
          .timeout(const Duration(seconds: 20));
      return duration?.inMilliseconds;
    } catch (_) {
      return null;
    } finally {
      await probe.dispose();
    }
  }

  Future<void> _play(BriefingEntry entry) async {
    setState(() => _error = null);
    try {
      final target = await _ensurePlayable(entry);
      if (!mounted) return;
      if (target == null) {
        setState(() => _error = 'This briefing’s audio is not ready yet.');
        return;
      }
      // Build a coherent queue from the tapped item plus any already-cached
      // playable briefings, newest first.
      final queue = <Briefing>[target];
      for (final other in _entries) {
        if (other.resourceId == entry.resourceId) continue;
        final cached = _playable[other.resourceId];
        if (cached != null) queue.add(cached);
      }
      // Resume from the freshest persisted position (the recorder may have
      // written since the in-memory snapshot).
      final scope = _context;
      var positionMs = entry.positionMs;
      var completed = entry.completed;
      if (scope != null) {
        final persisted = await widget.journal.load(
          scope.workspaceId,
          scope.personId,
        );
        final current = persisted.firstWhere(
          (e) => e.resourceId == entry.resourceId,
          orElse: () => entry,
        );
        positionMs = current.positionMs;
        completed = current.completed;
      }
      if (!mounted) return;
      final resume = Duration(
        milliseconds: positionMs.clamp(0, target.duration.inMilliseconds),
      );
      await widget.playback.replaceFeed(
        queue,
        initialPosition: completed ? Duration.zero : resume,
      );
      if (!mounted) return;
      await Navigator.of(context).push<void>(
        MaterialPageRoute<void>(
          builder: (_) => BriefingsPlayer(handler: widget.playback),
        ),
      );
      // The player popped: reload journaled progress so the list reflects what
      // the recorder persisted during playback.
      if (!mounted || scope == null) return;
      final refreshed = await widget.journal.load(
        scope.workspaceId,
        scope.personId,
      );
      if (!mounted) return;
      setState(() => _entries = refreshed);
      _rebuildCachedPlayable();
    } on BriefingsApiFailure catch (failure) {
      if (mounted) setState(() => _error = failure.message);
    } catch (_) {
      if (mounted) {
        setState(() => _error = 'Could not start playback. Please try again.');
      }
    }
  }

  Future<void> _compose() async {
    final intent = await Navigator.of(context).push<SubmissionIntent>(
      MaterialPageRoute<SubmissionIntent>(
        builder: (_) => const BriefingsCompose(),
      ),
    );
    if (!mounted || intent == null) return;
    final scope = _context;
    if (scope == null) return;
    setState(() {
      _loading = true;
      _error = null;
    });
    try {
      final submission = await widget.api.submit(intent);
      final entry = BriefingEntry(
        resourceId: submission.resourceId,
        title: intent.title.trim(),
        submittedAt: DateTime.now().toUtc(),
        withAudio: intent.withAudio,
      );
      await widget.journal.add(scope.workspaceId, scope.personId, entry);
      if (!mounted) return;
      setState(() => _entries = [entry, ..._entries]);
      await _refresh();
    } on BriefingsApiFailure catch (failure) {
      if (mounted) {
        setState(() {
          _loading = false;
          _error = failure.message;
        });
      }
    } catch (_) {
      if (mounted) {
        setState(() {
          _loading = false;
          _error = 'Could not submit the briefing. Please try again.';
        });
      }
    }
  }

  Future<void> _signOut() async {
    if (_signingOut) return;
    setState(() => _signingOut = true);
    _revision++;
    try {
      await _progress?.close();
      await widget.playback.stop();
      await widget.journal.clearAudio();
      await widget.session.signOut();
      _playable.clear();
      await widget.onSignOut();
    } catch (_) {
      if (mounted) {
        setState(() {
          _signingOut = false;
          _error = 'Could not sign out. Please try again.';
        });
      }
    }
  }

  @override
  void dispose() {
    unawaited(_progress?.close());
    super.dispose();
  }

  String _statusLabel(BriefingEntry entry) {
    if (entry.playable) return entry.completed ? 'Listened' : 'Ready to listen';
    if (entry.scriptReady) {
      return entry.withAudio ? 'Preparing audio…' : 'Script ready';
    }
    return 'Preparing…';
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(
      title: const Text('Your briefings'),
      actions: [
        IconButton(
          tooltip: 'Refresh',
          onPressed: _refreshing ? null : () => unawaited(_refresh()),
          icon: _refreshing
              ? const SizedBox(
                  width: 18,
                  height: 18,
                  child: CircularProgressIndicator(strokeWidth: 2),
                )
              : const Icon(Icons.refresh_rounded),
        ),
        IconButton(
          tooltip: 'Sign out',
          onPressed: _signingOut ? null : () => unawaited(_signOut()),
          icon: const Icon(Icons.logout_rounded),
        ),
      ],
    ),
    floatingActionButton: FloatingActionButton.extended(
      onPressed: _signingOut ? null : () => unawaited(_compose()),
      icon: const Icon(Icons.edit_note),
      label: const Text('New briefing'),
    ),
    body: _loading
        ? const Center(child: CircularProgressIndicator())
        : _entries.isEmpty
        ? _empty()
        : RefreshIndicator(
            onRefresh: _refresh,
            child: ListView.separated(
              padding: const EdgeInsets.fromLTRB(20, 12, 20, 96),
              itemCount: _entries.length + (_error != null ? 1 : 0),
              separatorBuilder: (_, __) => const SizedBox(height: 12),
              itemBuilder: (context, index) {
                if (_error != null && index == 0) {
                  return _errorBanner();
                }
                final entry = _entries[index - (_error != null ? 1 : 0)];
                return _card(entry);
              },
            ),
          ),
  );

  Widget _errorBanner() => Container(
    padding: const EdgeInsets.all(16),
    decoration: BoxDecoration(
      color: Theme.of(context).colorScheme.errorContainer,
      borderRadius: BorderRadius.circular(16),
    ),
    child: Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Text(_error!),
        if (_denied)
          TextButton(
            onPressed: () => unawaited(_signOut()),
            child: const Text('Sign in again'),
          ),
      ],
    ),
  );

  Widget _empty() => Center(
    child: Padding(
      padding: const EdgeInsets.all(32),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          const ProsodyMark(size: 72),
          const SizedBox(height: 28),
          Text(
            'A little quiet, for now.',
            style: Theme.of(context).textTheme.headlineMedium,
          ),
          const SizedBox(height: 16),
          const Text(
            'Submit your first briefing and it will appear here once it is '
            'published. Nothing is shown until the service has really prepared it.',
            textAlign: TextAlign.center,
          ),
          if (_error != null) ...[
            const SizedBox(height: 16),
            Text(
              _error!,
              textAlign: TextAlign.center,
              style: TextStyle(color: Theme.of(context).colorScheme.error),
            ),
          ],
          const SizedBox(height: 24),
          OutlinedButton(
            onPressed: () => unawaited(_refresh()),
            child: const Text('Refresh'),
          ),
        ],
      ),
    ),
  );

  Widget _card(BriefingEntry entry) {
    final playable = entry.playable;
    return Card(
      child: InkWell(
        borderRadius: BorderRadius.circular(16),
        onTap: playable ? () => unawaited(_play(entry)) : null,
        child: Padding(
          padding: const EdgeInsets.all(20),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Row(
                children: [
                  Expanded(
                    child: Text(
                      entry.title,
                      style: Theme.of(context).textTheme.titleMedium,
                      maxLines: 2,
                      overflow: TextOverflow.ellipsis,
                    ),
                  ),
                  if (playable)
                    const Icon(Icons.play_circle_outline_rounded, size: 28),
                ],
              ),
              const SizedBox(height: 8),
              Text(
                _statusLabel(entry),
                style: Theme.of(context).textTheme.bodySmall,
              ),
              if (playable && entry.audioDurationMs != null)
                Padding(
                  padding: const EdgeInsets.only(top: 4),
                  child: Text(
                    _formatDuration(
                      Duration(milliseconds: entry.audioDurationMs!),
                    ),
                    style: Theme.of(context).textTheme.bodySmall,
                  ),
                ),
            ],
          ),
        ),
      ),
    );
  }

  String _formatDuration(Duration value) =>
      '${value.inMinutes}:${(value.inSeconds % 60).toString().padLeft(2, '0')}';
}
