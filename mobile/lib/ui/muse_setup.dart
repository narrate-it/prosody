import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

const _request =
    '''Connect a custom remote MCP server named Prosody using Streamable HTTP.
Server URL: https://api.prosody.chat/mcp
OAuth public client ID: prosody-meta-muse-v1
Use PKCE S256, no client secret, and request only prosody.messages.submit-text.
Open the consent screen for me. Wait for my approval before sending anything.''';

Future<void> showMuseSetup(BuildContext context) async {
  await showModalBottomSheet<void>(
    context: context,
    showDragHandle: true,
    isScrollControlled: true,
    builder: (context) => SafeArea(
      child: SingleChildScrollView(
        padding: const EdgeInsets.fromLTRB(24, 0, 24, 24),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Text(
              'Connect Muse',
              style: Theme.of(context).textTheme.headlineMedium,
            ),
            const SizedBox(height: 12),
            const Text(
              'Paste this message into Muse. When the browser opens, sign in with the same Prosody account and review the request.',
            ),
            const SizedBox(height: 16),
            const SelectableText(_request),
            const SizedBox(height: 20),
            FilledButton.icon(
              icon: const Icon(Icons.copy_rounded),
              label: const Text('Copy setup message'),
              onPressed: () async {
                await Clipboard.setData(const ClipboardData(text: _request));
                if (!context.mounted) return;
                Navigator.pop(context);
              },
            ),
            TextButton(
              onPressed: () async {
                await Clipboard.setData(
                  const ClipboardData(text: 'prosody-meta-muse-v1'),
                );
                if (context.mounted) Navigator.pop(context);
              },
              child: const Text('Copy client ID only'),
            ),
          ],
        ),
      ),
    ),
  );
}
