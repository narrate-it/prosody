import 'dart:async';

import 'package:flutter/services.dart';

import 'package:flutter/material.dart';

import '../data/briefings_session.dart';
import 'scene_art.dart';
import 'scene_timeline.dart';

class BriefingsSignIn extends StatefulWidget {
  final BriefingsSession session;
  final Future<void> Function() onSignedIn;
  const BriefingsSignIn({
    super.key,
    required this.session,
    required this.onSignedIn,
  });
  @override
  State<BriefingsSignIn> createState() => _BriefingsSignInState();
}

class _BriefingsSignInState extends State<BriefingsSignIn> {
  final _email = TextEditingController();
  final _code = TextEditingController();
  static const _links = MethodChannel('run.prosody/associated_links');
  bool _busy = false, _sent = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    _links.setMethodCallHandler((call) async {
      if (call.method == 'link') await _open(call.arguments as String);
    });
    unawaited(_initialLink());
  }

  Future<void> _initialLink() async {
    try {
      final url = await _links.invokeMethod<String>('take');
      if (mounted && url != null) await _open(url);
    } on MissingPluginException {
      return;
    }
  }

  Future<void> _open(String url) =>
      _run(() => widget.session.confirmLink(url, associated: true));

  @override
  void dispose() {
    _links.setMethodCallHandler(null);
    _email.dispose();
    _code.dispose();
    super.dispose();
  }

  Future<void> _run(
    Future<void> Function() action, {
    bool sending = false,
    bool cancelling = false,
  }) async {
    if (_busy) return;
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      await action();
      if (!mounted) return;
      if (cancelling) {
        _code.clear();
        _email.clear();
        setState(() => _sent = false);
      } else if (sending) {
        _code.clear();
        setState(() => _sent = true);
      } else {
        await widget.onSignedIn();
      }
    } on BriefingsSessionFailure catch (e) {
      if (mounted) setState(() => _error = e.message);
    } on PlatformException catch (e) {
      if (mounted && e.code != 'cancelled') {
        setState(() => _error = 'Could not sign in. Try an email code.');
      }
    } catch (_) {
      if (mounted) {
        setState(() => _error = 'Could not sign in. Please try again.');
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  void _request() => unawaited(
    _run(() => widget.session.requestLink(_email.text), sending: true),
  );

  @override
  Widget build(BuildContext context) => Scaffold(
    body: SafeArea(
      child: SingleChildScrollView(
        padding: const EdgeInsets.all(32),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            if (!_sent)
              const ClipRRect(
                borderRadius: BorderRadius.all(Radius.circular(24)),
                child: SizedBox(
                  height: 128,
                  child: SceneArt(scene: Scene.dawn),
                ),
              ),
            const SizedBox(height: 28),
            Text(
              _sent ? 'Check your email' : 'Welcome to Prosody',
              style: Theme.of(context).textTheme.headlineMedium,
            ),
            const SizedBox(height: 12),
            Text(
              _sent
                  ? 'Enter the six-digit code sent to ${_email.text.trim()}.'
                  : 'Use a passkey or enter your email to sign in or create your account.',
              style: const TextStyle(fontSize: 16, height: 1.5),
            ),
            const SizedBox(height: 28),
            if (!_sent) ...[
              FilledButton.icon(
                onPressed: _busy
                    ? null
                    : () => _run(widget.session.signInWithPasskey),
                icon: const Icon(Icons.fingerprint),
                label: const Text('Sign in with a passkey'),
              ),
              const SizedBox(height: 20),
              TextField(
                controller: _email,
                enabled: !_busy,
                keyboardType: TextInputType.emailAddress,
                autofillHints: const [AutofillHints.email],
                autocorrect: false,
                onSubmitted: (_) => _request(),
                decoration: const InputDecoration(
                  labelText: 'Account email',
                  border: OutlineInputBorder(),
                ),
              ),
              const SizedBox(height: 16),
              OutlinedButton(
                onPressed: _busy ? null : _request,
                child: const Text('Continue'),
              ),
            ] else ...[
              TextField(
                key: const ValueKey('verification'),
                controller: _code,
                autofocus: true,
                readOnly: _busy,
                keyboardType: TextInputType.number,
                autofillHints: const [AutofillHints.oneTimeCode],
                enableSuggestions: false,
                autocorrect: false,
                inputFormatters: [
                  FilteringTextInputFormatter.digitsOnly,
                  LengthLimitingTextInputFormatter(6),
                ],
                style: const TextStyle(fontSize: 26, letterSpacing: 6),
                textAlign: TextAlign.center,
                decoration: const InputDecoration(
                  labelText: 'Verification code',
                  border: OutlineInputBorder(),
                ),
                onChanged: (value) {
                  if (value.length == 6) {
                    unawaited(_run(() => widget.session.confirmCode(value)));
                  }
                },
              ),
              const SizedBox(height: 16),
              TextButton(
                onPressed: _busy ? null : _request,
                child: const Text('Send a new code'),
              ),
              TextButton(
                onPressed: _busy
                    ? null
                    : () =>
                          _run(widget.session.cancelPending, cancelling: true),
                child: const Text('Use another email'),
              ),
            ],
            if (_busy) const LinearProgressIndicator(),
            if (_error != null)
              Semantics(
                liveRegion: true,
                child: Text(
                  _error!,
                  style: TextStyle(color: Theme.of(context).colorScheme.error),
                ),
              ),
          ],
        ),
      ),
    ),
  );
}
