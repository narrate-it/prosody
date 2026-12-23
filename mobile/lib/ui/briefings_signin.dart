import 'dart:async';

import 'package:flutter/services.dart';

import 'package:flutter/material.dart';

import '../data/briefings_session.dart';
import 'theme.dart';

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
            const SizedBox(height: 24),
            const Align(
              alignment: Alignment.centerLeft,
              child: ProsodyMark(size: 72),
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
                  : 'Sign in or create an account with your email. If you’re new, we’ll create your account only after you verify your email.',
              style: const TextStyle(fontSize: 16, height: 1.5),
            ),
            const SizedBox(height: 28),
            if (!_sent) ...[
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
              FilledButton(
                onPressed: _busy ? null : _request,
                child: const Text('Continue'),
              ),
              TextButton.icon(
                onPressed: _busy
                    ? null
                    : () => _run(widget.session.signInWithPasskey),
                icon: const Icon(Icons.key),
                label: const Text('Sign in with a passkey'),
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
