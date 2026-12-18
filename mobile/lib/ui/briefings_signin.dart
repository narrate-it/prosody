import 'dart:async';

import 'package:flutter/material.dart';

import '../data/briefings_session.dart';
import 'theme.dart';

/// Native passwordless sign-in for the live operations lane. The person enters
/// their account email, receives a magic link, and pastes that link back here so
/// the session cookie lands in THIS app (a Safari tap would sign in Safari).
/// Truthful busy/error states; no credential is ever displayed or logged.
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
  final _link = TextEditingController();
  bool _busy = false, _linkSent = false;
  String? _error;

  @override
  void dispose() {
    _email.dispose();
    _link.dispose();
    super.dispose();
  }

  Future<void> _request() async {
    if (_busy) return;
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      await widget.session.requestLink(_email.text);
      if (mounted) setState(() => _linkSent = true);
    } on BriefingsSessionFailure catch (failure) {
      if (mounted) setState(() => _error = failure.message);
    } catch (_) {
      if (mounted) {
        setState(() => _error = 'Could not send a sign-in link. Please try again.');
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<void> _confirm() async {
    if (_busy) return;
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      await widget.session.confirmLink(_link.text);
      await widget.onSignedIn();
    } on BriefingsSessionFailure catch (failure) {
      if (mounted) setState(() => _error = failure.message);
    } catch (_) {
      if (mounted) {
        setState(() => _error = 'Could not confirm sign-in. Please try again.');
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    body: SafeArea(
      child: SingleChildScrollView(
        padding: const EdgeInsets.all(32),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            const SizedBox(height: 24),
            const ProsodyMark(size: 72),
            const SizedBox(height: 28),
            Text(
              'Sign in to Prosody',
              style: Theme.of(context).textTheme.headlineMedium,
            ),
            const SizedBox(height: 12),
            const Text(
              'We’ll email you a one-time sign-in link. Open the email, copy the '
              'link, and paste it below. The link signs in this app only.',
              style: TextStyle(fontSize: 16, height: 1.5),
            ),
            const SizedBox(height: 28),
            TextField(
              controller: _email,
              keyboardType: TextInputType.emailAddress,
              autofillHints: const [AutofillHints.email],
              autocorrect: false,
              decoration: const InputDecoration(
                labelText: 'Account email',
                border: OutlineInputBorder(),
              ),
            ),
            const SizedBox(height: 16),
            SizedBox(
              width: double.infinity,
              child: FilledButton(
                onPressed: _busy ? null : _request,
                child: Text(_busy && !_linkSent ? 'Sending…' : 'Email me a link'),
              ),
            ),
            if (_linkSent) ...[
              const SizedBox(height: 28),
              const Text(
                'Check your email. Copy the sign-in link and paste it here.',
                style: TextStyle(fontSize: 16, height: 1.5),
              ),
              const SizedBox(height: 12),
              TextField(
                controller: _link,
                autocorrect: false,
                enableSuggestions: false,
                maxLines: 2,
                decoration: const InputDecoration(
                  labelText: 'Sign-in link',
                  hintText: 'https://api.prosody.chat/magic-link?…',
                  border: OutlineInputBorder(),
                ),
              ),
              const SizedBox(height: 16),
              SizedBox(
                width: double.infinity,
                child: FilledButton(
                  onPressed: _busy ? null : _confirm,
                  child: Text(_busy ? 'Confirming…' : 'Continue'),
                ),
              ),
            ],
            if (_error != null) ...[
              const SizedBox(height: 20),
              Text(
                _error!,
                style: TextStyle(color: Theme.of(context).colorScheme.error),
              ),
            ],
          ],
        ),
      ),
    ),
  );
}
