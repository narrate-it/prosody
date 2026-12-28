import 'dart:async';
import 'dart:io';

import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:just_audio/just_audio.dart' as audio;

import '../data/briefings_api.dart';
import '../data/briefings_journal.dart';
import '../data/briefings_models.dart';
import '../data/briefings_session.dart';
import '../data/models.dart';
import '../playback/handler.dart';
import '../playback/local_progress.dart';
import 'briefing_scene.dart';
import 'briefings_compose.dart';
import 'briefings_player.dart';
import 'muse_setup.dart';
import 'scene_timeline.dart';
import 'theme.dart';

/// Personal inbox. Only the server determines which briefings are visible.
class BriefingsHome extends StatefulWidget {
  final BriefingsApi api;
  final bool developerCompose;
  final BriefingsSession session;
  final BriefingsStore journal;
  final ProsodyPlayback playback;
  final Future<void> Function() onSignOut;
  const BriefingsHome({
    super.key,
    this.developerCompose = const bool.fromEnvironment('PROSODY_DEV_COMPOSE'),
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
  bool _library = false;
  final _pages = PageController(keepPage: false);
  final _timelines = <String, SceneTimeline>{};
  int _index = 0;

  final _loadingScripts = <(String, int)>{};

  int get _playingIndex {
    final item = widget.playback.current;
    return _entries.indexWhere(
      (e) => e.resourceId == item?.id && e.audioSha256 == item?.renditionId,
    );
  }

  void _followPlayback() {
    if (_library || _signingOut || _refreshing || _starting != null) return;
    final index = _playingIndex;
    if (index < 0 || !_pages.hasClients) return;
    if (index != _index) {
      _index = index;
      _pages.jumpToPage(index);
    }
    unawaited(_loadTimeline(_entries[index], _revision));
  }

  void _markCompleted() {
    final index = _playingIndex;
    if (index < 0 || _signingOut) return;
    setState(() {
      _entries[index] = _entries[index].copyWith(
        completed: true,
        positionMs: widget.playback.duration.inMilliseconds,
      );
    });
  }

  Future<void> _loadTimeline(BriefingEntry entry, int revision) async {
    final key = (entry.resourceId, revision);
    if (_timelines.containsKey(entry.resourceId) || !_loadingScripts.add(key)) {
      return;
    }
    try {
      final script = await widget.api.publishedScript(entry.resourceId);
      if (!_current(entry, revision) ||
          script == null ||
          script.resourceId != entry.resourceId) {
        return;
      }
      final audio = _playable[entry.resourceId];
      if (audio == null || audio.renditionId != entry.audioSha256) return;
      setState(() {
        _timelines[entry.resourceId] = SceneTimeline(
          entry.title,
          script.script,
          audio.duration,
        );
      });
    } catch (_) {
      // Playback remains available with the cover if the script is offline.
    } finally {
      _loadingScripts.remove(key);
    }
  }

  Future<void> _toggle(BriefingEntry entry) async {
    if (_starting != null || _refreshing || _signingOut) return;
    if (!entry.playable) return _readScript(entry);
    final handler = widget.playback;
    if (handler.failure.value == null &&
        handler.current?.id == entry.resourceId &&
        handler.current?.renditionId == entry.audioSha256) {
      if (handler.isPlaying) {
        await handler.pause();
      } else {
        unawaited(_loadTimeline(entry, _revision));
        await handler.play();
      }
      return;
    }
    await _play(entry, inline: true);
  }

  Future<void> _changePage(int index) async {
    if (_index == index ||
        _refreshing ||
        _signingOut ||
        index >= _entries.length) {
      return;
    }
    final entry = _entries[index];
    final resume = widget.playback.isPlaying || _starting != null;
    final revision = ++_revision;
    setState(() {
      _index = index;
      _starting = null;
      _error = null;
    });
    await _progress?.checkpoint();
    if (!_current(entry, revision)) return;
    await widget.playback.stop();
    if (_current(entry, revision) && resume && entry.playable) {
      await _play(entry, inline: true);
    }
  }

  Widget _feed() => Scaffold(
    backgroundColor: const Color(0xFF060913),
    body: Stack(
      children: [
        PageView.builder(
          controller: _pages,
          scrollDirection: Axis.vertical,
          physics: _refreshing ? const NeverScrollableScrollPhysics() : null,
          itemCount: _entries.length,
          onPageChanged: (index) => unawaited(_changePage(index)),
          itemBuilder: (context, index) {
            final entry = _entries[index];
            return BriefingScene(
              key: ValueKey(entry.resourceId),
              entry: entry,
              playback: widget.playback,
              timeline: _timelines[entry.resourceId],
              status: _statusLabel(entry),
              busy: _starting != null && _index == index,
              onTap: () => unawaited(_toggle(entry)),
              onRead: () => unawaited(_readScript(entry)),
            );
          },
        ),
        SafeArea(
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 12),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                IconTheme(
                  data: const IconThemeData(color: Colors.white),
                  child: Row(
                    children: [
                      const Expanded(
                        child: Text(
                          'Prosody',
                          style: TextStyle(
                            color: Colors.white,
                            fontSize: 22,
                            fontWeight: FontWeight.w800,
                          ),
                        ),
                      ),
                      IconButton(
                        tooltip: 'Library',
                        icon: const Icon(Icons.library_music_outlined),
                        onPressed: () => setState(() => _library = true),
                      ),
                      IconButton(
                        tooltip: 'Connect Muse',
                        icon: const Icon(Icons.add_link),
                        onPressed: () => unawaited(showMuseSetup(context)),
                      ),
                      IconButton(
                        tooltip: 'Refresh',
                        icon: const Icon(Icons.refresh_rounded),
                        onPressed: _refreshing
                            ? null
                            : () => unawaited(_refresh()),
                      ),
                      IconButton(
                        tooltip: 'Sign out',
                        icon: const Icon(Icons.logout_rounded),
                        onPressed: _signingOut
                            ? null
                            : () => unawaited(_signOut()),
                      ),
                    ],
                  ),
                ),
                if (_refreshing) const LinearProgressIndicator(),
                if (_error != null) _errorBanner(),
              ],
            ),
          ),
        ),
      ],
    ),
  );

  BriefingsContext? _context;
  List<BriefingEntry> _entries = [];
  final Map<String, Briefing> _playable = {};
  LocalProgressRecorder? _progress;
  bool _loading = true, _refreshing = false, _signingOut = false;
  String? _error;
  bool _denied = false;
  int _revision = 0;
  int? _starting;

  @override
  void initState() {
    super.initState();
    widget.playback.location.addListener(_followPlayback);
    widget.playback.completed.addListener(_markCompleted);
    unawaited(_initialize());
  }

  Future<void> _initialize() async {
    final revision = _revision;
    try {
      final context = await widget.session.context(refresh: true);
      if (!mounted || revision != _revision) return;
      setState(() {
        _context = context;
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
    if (_refreshing || _signingOut) return;
    if (context == null) {
      setState(() => _loading = true);
      return _initialize();
    }
    final revision = ++_revision;
    setState(() => _refreshing = true);
    try {
      if (_starting != null) {
        _starting = null;
        await widget.playback.stop();
      }
      if (!mounted || revision != _revision) return;
      final items = await widget.api.inbox(context);
      if (!mounted || revision != _revision) return;
      final updated = await widget.journal.syncInbox(
        context.workspaceId,
        context.personId,
        items,
      );
      if (!mounted || revision != _revision) return;
      _playable.clear();
      final prior = {for (final entry in _entries) entry.resourceId: entry};
      final unchanged = {
        for (final entry in updated)
          if (prior[entry.resourceId]?.audioSha256 == entry.audioSha256 &&
              prior[entry.resourceId]?.scriptPublishedAt ==
                  entry.scriptPublishedAt)
            entry.resourceId,
      };
      _timelines.removeWhere((id, _) => !unchanged.contains(id));
      final current = widget.playback.current;
      if (current != null &&
          !updated.any(
            (e) =>
                e.resourceId == current.id &&
                e.audioSha256 == current.renditionId,
          )) {
        await widget.playback.stop();
        if (!mounted || revision != _revision) return;
      }
      setState(() {
        _entries = [
          for (final item in updated)
            if (prior[item.resourceId]?.completed == true &&
                prior[item.resourceId]?.audioSha256 == item.audioSha256)
              item.copyWith(
                completed: true,
                positionMs: prior[item.resourceId]!.positionMs,
              )
            else
              item,
        ];
        _error = null;
        _denied = false;
        _loading = false;
      });
      _rebuildCachedPlayable();
      if (_pages.hasClients && updated.isNotEmpty) {
        final active = updated.indexWhere((e) => e.resourceId == current?.id);
        _index = active < 0 ? 0 : active;
        _pages.jumpToPage(_index);
        if (active >= 0) unawaited(_loadTimeline(updated[active], revision));
      }
    } on BriefingsApiFailure catch (failure) {
      if (mounted && revision == _revision) {
        setState(() {
          _loading = false;
          _refreshing = false;
          _denied = failure.status == 401 || failure.status == 403;
          if (_denied) {
            _timelines.clear();
            _entries = [];
            _playable.clear();
          }
          _error = failure.message;
        });
        if (_denied) await widget.playback.stop();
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
        if (_error != null && !_denied) _followPlayback();
      }
    }
  }

  void _rebuildCachedPlayable() {
    for (final entry in _entries) {
      if (!entry.playable || entry.audioDurationMs == null) continue;
      final file = widget.journal.audioFile(entry.audioSha256!);
      if (!file.existsSync()) continue;
      _playable[entry.resourceId] = _briefing(
        entry,
        file,
        entry.audioDurationMs!,
      );
    }
  }

  Briefing _briefing(BriefingEntry entry, File file, int durationMs) =>
      Briefing(
        id: entry.resourceId,
        renditionId: entry.audioSha256!,
        title: entry.title,
        agent: 'Prosody',
        status: 'ready',
        source: '',
        script: '',
        segments: [
          Segment(
            id: 'audio',
            kind: 'audio',
            media: Uri.file(file.path),
            duration: Duration(milliseconds: durationMs),
          ),
        ],
      );

  bool _current(BriefingEntry entry, int revision) =>
      mounted &&
      !_signingOut &&
      revision == _revision &&
      _entries.any(
        (item) =>
            item.resourceId == entry.resourceId &&
            item.audioSha256 == entry.audioSha256,
      );

  /// Ensures the private audio is fetched (with the session credential), hash
  /// verified, cached and duration-probed, then returns its playable briefing.
  Future<Briefing?> _ensurePlayable(BriefingEntry entry, int revision) async {
    final existing = _playable[entry.resourceId];
    if (existing != null) return existing;
    if (!entry.playable) return null;
    final file = widget.journal.audioFile(entry.audioSha256!);
    int? durationMs = entry.audioDurationMs;
    final exists = durationMs != null && await file.exists();
    if (!_current(entry, revision)) return null;
    if (!exists) {
      final published = await widget.api.publishedAudio(entry.resourceId);
      if (!_current(entry, revision) ||
          published == null ||
          published.sha256 != entry.audioSha256) {
        return null;
      }
      final written = await widget.journal.writeAudio(
        published.sha256,
        published.bytes,
      );
      if (!_current(entry, revision)) return null;
      durationMs = await _probeDuration(written);
      if (!_current(entry, revision)) return null;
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
      if (!_current(entry, revision)) return null;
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

  Future<void> _play(BriefingEntry entry, {bool inline = false}) async {
    if (_starting != null || _refreshing || _signingOut) return;
    final revision = _revision;
    _starting = revision;
    setState(() => _error = null);
    try {
      final target = await _ensurePlayable(entry, revision);
      if (!_current(entry, revision)) return;
      if (target == null) {
        setState(() => _error = 'This briefing’s audio is not ready yet.');
        return;
      }
      // Build a coherent queue from the tapped item plus any already-cached
      // playable briefings, newest first.
      final queue = <Briefing>[target];
      if (!inline) {
        for (final other in _entries) {
          if (other.resourceId == entry.resourceId) continue;
          final cached = _playable[other.resourceId];
          if (cached != null) queue.add(cached);
        }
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
      if (!_current(entry, revision)) return;
      final resume = Duration(
        milliseconds: positionMs.clamp(0, target.duration.inMilliseconds),
      );
      await widget.playback.replaceFeed(
        queue,
        initialPosition: completed ? Duration.zero : resume,
      );
      if (!mounted || !_current(entry, revision)) return;
      if (inline) {
        unawaited(_loadTimeline(entry, revision));
        return;
      }
      _starting = null;
      await Navigator.of(context).push<void>(
        MaterialPageRoute<void>(
          builder: (_) => BriefingsPlayer(handler: widget.playback),
        ),
      );
      // The player popped: reload journaled progress so the list reflects what
      // the recorder persisted during playback.
      if (!_current(entry, revision) || scope == null) return;
      final refreshed = await widget.journal.load(
        scope.workspaceId,
        scope.personId,
      );
      if (!_current(entry, revision)) return;
      setState(() => _entries = refreshed);
      _rebuildCachedPlayable();
    } on BriefingsApiFailure catch (failure) {
      if (_current(entry, revision)) setState(() => _error = failure.message);
    } catch (_) {
      if (_current(entry, revision)) {
        setState(() => _error = 'Could not start playback. Please try again.');
      }
    } finally {
      if (mounted && _starting == revision) setState(() => _starting = null);
    }
  }

  Future<void> _readScript(BriefingEntry entry) async {
    final revision = _revision;
    try {
      final script = await widget.api.publishedScript(entry.resourceId);
      if (!mounted || revision != _revision) return;
      if (script == null || script.resourceId != entry.resourceId) {
        setState(() => _error = 'This briefing is unavailable.');
        return;
      }
      await Navigator.of(context).push<void>(
        MaterialPageRoute(
          builder: (_) => Scaffold(
            appBar: AppBar(title: Text(script.title)),
            body: SafeArea(
              child: SingleChildScrollView(
                padding: const EdgeInsets.all(24),
                child: SelectableText(
                  script.script,
                  style: const TextStyle(fontSize: 18, height: 1.5),
                ),
              ),
            ),
          ),
        ),
      );
    } catch (_) {
      if (mounted && revision == _revision) {
        setState(
          () => _error = 'Could not load this briefing. Please try again.',
        );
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
      await widget.api.submit(intent);
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        const SnackBar(content: Text('Submitted. Refresh after publication.')),
      );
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
    widget.playback.location.removeListener(_followPlayback);
    widget.playback.completed.removeListener(_markCompleted);
    _pages.dispose();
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
  Widget build(BuildContext context) =>
      !_library &&
          _entries.isNotEmpty &&
          !(kDebugMode && widget.developerCompose)
      ? _feed()
      : Scaffold(
          appBar: AppBar(
            leading: _library
                ? BackButton(
                    onPressed: () {
                      _index = 0;
                      setState(() => _library = false);
                      WidgetsBinding.instance.addPostFrameCallback((_) {
                        if (mounted) _followPlayback();
                      });
                    },
                  )
                : null,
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
          floatingActionButton: kDebugMode && widget.developerCompose
              ? FloatingActionButton.extended(
                  onPressed: _signingOut ? null : () => unawaited(_compose()),
                  icon: const Icon(Icons.edit_note),
                  label: const Text('New briefing'),
                )
              : null,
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
    child: SingleChildScrollView(
      padding: const EdgeInsets.all(32),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          const ProsodyMark(size: 72),
          const SizedBox(height: 28),
          Text(
            _error == null ? 'Your inbox is empty' : 'Inbox unavailable',
            textAlign: TextAlign.center,
            style: Theme.of(context).textTheme.headlineMedium,
          ),
          const SizedBox(height: 16),
          if (_error == null)
            const Text(
              'Briefings sent to you will appear here.',
              textAlign: TextAlign.center,
            )
          else
            _errorBanner(),
          const SizedBox(height: 24),
          if (_error == null)
            FilledButton.icon(
              onPressed: () => unawaited(showMuseSetup(context)),
              icon: const Icon(Icons.add_link),
              label: const Text('Connect Muse'),
            ),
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
        onTap: () => unawaited(playable ? _play(entry) : _readScript(entry)),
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
                  IconButton(
                    tooltip: 'Read briefing',
                    onPressed: () => unawaited(_readScript(entry)),
                    icon: const Icon(Icons.article_outlined),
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
