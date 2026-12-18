import 'dart:async';

import 'package:audio_service/audio_service.dart';
import 'package:flutter/material.dart';
import 'package:path_provider/path_provider.dart';

import 'data/api.dart';
import 'data/briefings_api.dart';
import 'data/briefings_journal.dart';
import 'data/briefings_session.dart';
import 'data/service_configuration.dart';
import 'data/session.dart';
import 'playback/handler.dart';
import 'ui/briefings_home.dart';
import 'ui/briefings_signin.dart';
import 'ui/feed.dart';
import 'ui/theme.dart';

Future<void> main() async {
  WidgetsFlutterBinding.ensureInitialized();
  final playback = await AudioService.init<ProsodyPlayback>(
    builder: ProsodyPlayback.new,
    config: const AudioServiceConfig(
      androidNotificationChannelId: 'run.prosody.playback',
      androidNotificationChannelName: 'Prosody playback',
      androidNotificationOngoing: true,
    ),
  );
  await playback.configure();
  // The full-service production entry point wires the LIVE session-protected
  // briefing operations (cookie + CSRF). The preserved PKCE `ProsodyApp`
  // composition below remains the qualified #88/#89 sign-in / `/prosody/v1`
  // path and is still exercised by its own journey tests.
  runApp(
    BriefingsApp.fromReleaseInputs(
      playback: playback,
      origin: const String.fromEnvironment('PROSODY_ORIGIN'),
      issuer: const String.fromEnvironment('PROSODY_ISSUER_ORIGIN'),
      audience: const String.fromEnvironment('PROSODY_RESOURCE_AUDIENCE'),
    ),
  );
}

/// Production full-service composition: native magic-link cookie sign-in plus
/// the live submit -> read -> listen operations. Invalid release inputs stay
/// unavailable; there is no preview-data fallback.
class BriefingsApp extends StatefulWidget {
  final BriefingsSession? session;
  final ProsodyPlayback playback;
  final Uri? origin;
  const BriefingsApp({
    super.key,
    this.session,
    required this.playback,
    this.origin,
  });

  factory BriefingsApp.fromReleaseInputs({
    Key? key,
    required ProsodyPlayback playback,
    String origin = '',
    String issuer = '',
    String audience = '',
  }) {
    ServiceConfiguration? configuration;
    try {
      configuration = ServiceConfiguration.parse(
        origin: origin,
        issuer: issuer,
        audience: audience,
      );
    } on FormatException {
      // Never activate a partial binding or fall back to preview data.
    }
    return BriefingsApp(
      key: key,
      playback: playback,
      origin: configuration?.origin,
      session: configuration?.createBriefingsSession(),
    );
  }

  @override
  State<BriefingsApp> createState() => _BriefingsAppState();
}

class _BriefingsAppState extends State<BriefingsApp> {
  BriefingsApi? _api;
  BriefingsJournal? _journal;
  bool _signedIn = false, _busy = true;
  String? _error;

  @override
  void initState() {
    super.initState();
    unawaited(_restore());
  }

  Future<void> _restore() async {
    try {
      final session = widget.session;
      if (session == null) {
        if (mounted) {
          setState(() => _error = 'Sign-in is not available in this build.');
        }
        return;
      }
      if (widget.origin == null || !widget.origin!.hasScheme) {
        throw StateError('This build has no service configuration.');
      }
      final support = await getApplicationSupportDirectory();
      _journal = BriefingsJournal(support);
      _api = BriefingsApi(widget.origin!, session);
      final restored = await session.restore();
      if (mounted) setState(() => _signedIn = restored);
    } on BriefingsSessionFailure catch (failure) {
      if (mounted) setState(() => _error = failure.message);
    } catch (_) {
      if (mounted) {
        setState(() => _error = 'This build cannot connect to Prosody yet.');
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  void dispose() {
    _api?.close();
    widget.session?.close();
    unawaited(widget.playback.dispose());
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => MaterialApp(
    title: 'Prosody',
    debugShowCheckedModeBanner: false,
    theme: prosodyTheme(Brightness.light),
    darkTheme: prosodyTheme(Brightness.dark),
    home: _signedIn && _api != null && _journal != null && widget.session != null
        ? BriefingsHome(
            api: _api!,
            session: widget.session!,
            journal: _journal!,
            playback: widget.playback,
            onSignOut: () async => setState(() => _signedIn = false),
          )
        : Scaffold(
            body: SafeArea(
              child: _busy
                  ? const Center(child: CircularProgressIndicator())
                  : widget.session == null
                  ? _unavailable()
                  : BriefingsSignIn(
                      session: widget.session!,
                      onSignedIn: () async => setState(() => _signedIn = true),
                    ),
            ),
          ),
  );

  Widget _unavailable() => Padding(
    padding: const EdgeInsets.all(32),
    child: Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        const Spacer(),
        const ProsodyMark(size: 80),
        const SizedBox(height: 32),
        Text(
          'Less reading.\nMore perspective.',
          style: Theme.of(context).textTheme.headlineLarge,
        ),
        const SizedBox(height: 20),
        const Text(
          'A quiet place for your agents’ briefings. Listen, watch, and carry on.',
          style: TextStyle(fontSize: 18, height: 1.5),
        ),
        const Spacer(),
        if (_error != null)
          Padding(
            padding: const EdgeInsets.only(bottom: 20),
            child: Text(_error!),
          ),
        const SizedBox(height: 20),
      ],
    ),
  );
}

/// Preserved #88/#89 native PKCE sign-in composition for the application-owned
/// `/prosody/v1` API. It is retained intact (and journey-tested) while the live
/// briefing operations above use the cookie-protected `/briefings` surface.
class ProsodyApp extends StatefulWidget {
  final InteractiveSession? session;
  final ProsodyPlayback playback;
  final Uri? origin;
  const ProsodyApp({
    super.key,
    this.session,
    required this.playback,
    this.origin,
  });

  /// Composes the actual entry-point binding; invalid inputs stay unavailable.
  factory ProsodyApp.fromReleaseInputs({
    Key? key,
    required ProsodyPlayback playback,
    String origin = '',
    String issuer = '',
    String audience = '',
  }) {
    ServiceConfiguration? configuration;
    try {
      configuration = ServiceConfiguration.parse(
        origin: origin,
        issuer: issuer,
        audience: audience,
      );
    } on FormatException {
      // Never activate a partial binding or fall back to preview data.
    }
    return ProsodyApp(
      key: key,
      playback: playback,
      origin: configuration?.origin,
      session: configuration?.createSession(),
    );
  }

  @override
  State<ProsodyApp> createState() => _ProsodyAppState();
}

class _ProsodyAppState extends State<ProsodyApp> {
  ProsodyApi? _api;
  bool _signedIn = false, _busy = true;
  String? _error;
  @override
  void initState() {
    super.initState();
    unawaited(_restore());
  }

  Future<void> _restore() async {
    try {
      final session = widget.session;
      if (session == null) {
        if (mounted) {
          setState(() => _error = 'Sign-in is not available in this build.');
        }
        return;
      }
      if (widget.origin == null || !widget.origin!.hasScheme) {
        throw StateError('This build has no service configuration.');
      }
      _api = ProsodyApi(widget.origin!, session);
      final restored = await session.restore();
      if (mounted) setState(() => _signedIn = restored);
    } catch (_) {
      if (mounted) {
        setState(() => _error = 'This build cannot connect to Prosody yet.');
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<void> _signIn() async {
    final session = widget.session;
    if (session == null) return;
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      await session.signIn();
      if (mounted) setState(() => _signedIn = true);
    } catch (_) {
      if (mounted) {
        setState(() => _error = 'Sign-in did not finish. Please try again.');
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  void dispose() {
    _api?.close();
    unawaited(widget.playback.dispose());
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => MaterialApp(
    title: 'Prosody',
    debugShowCheckedModeBanner: false,
    theme: prosodyTheme(Brightness.light),
    darkTheme: prosodyTheme(Brightness.dark),
    home: _signedIn && _api != null
        ? FeedScreen(
            api: _api!,
            playback: widget.playback,
            onSignOut: () => setState(() => _signedIn = false),
          )
        : Scaffold(
            body: SafeArea(
              child: Padding(
                padding: const EdgeInsets.all(32),
                child: Builder(
                  builder: (context) => Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      const Spacer(),
                      const ProsodyMark(size: 80),
                      const SizedBox(height: 32),
                      Text(
                        'Less reading.\nMore perspective.',
                        style: Theme.of(context).textTheme.headlineLarge,
                      ),
                      const SizedBox(height: 20),
                      const Text(
                        'A quiet place for your agents’ briefings. Listen, watch, and carry on.',
                        style: TextStyle(fontSize: 18, height: 1.5),
                      ),
                      const Spacer(),
                      if (_error != null)
                        Padding(
                          padding: const EdgeInsets.only(bottom: 20),
                          child: Text(_error!),
                        ),
                      SizedBox(
                        width: double.infinity,
                        child: FilledButton(
                          onPressed: _busy || _api == null ? null : _signIn,
                          child: Text(
                            _busy ? 'Connecting…' : 'Continue to Prosody',
                          ),
                        ),
                      ),
                      const SizedBox(height: 20),
                    ],
                  ),
                ),
              ),
            ),
          ),
  );
}
