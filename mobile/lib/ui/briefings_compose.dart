import 'package:flutter/material.dart';

import '../data/briefings_models.dart';

/// Compose a briefing submit intent (script rewrite + optional chained audio).
/// The form returns a validated [SubmissionIntent]; the caller owns the actual
/// network submit, journaling and refresh. Model/voice/prices are the reviewed
/// catalog figures, shown for transparency, not editable here.
class BriefingsCompose extends StatefulWidget {
  final BriefingCatalog catalog;
  const BriefingsCompose({super.key, this.catalog = const BriefingCatalog()});
  @override
  State<BriefingsCompose> createState() => _BriefingsComposeState();
}

class _BriefingsComposeState extends State<BriefingsCompose> {
  final _title = TextEditingController();
  final _source = TextEditingController();
  final _instructions = TextEditingController();
  bool _withAudio = true;
  String? _error;

  @override
  void dispose() {
    _title.dispose();
    _source.dispose();
    _instructions.dispose();
    super.dispose();
  }

  void _submit() {
    final intent = SubmissionIntent(
      title: _title.text,
      source: _source.text,
      instructions: _instructions.text,
      withAudio: _withAudio,
    );
    final invalid = intent.validate();
    if (invalid != null) {
      setState(() => _error = invalid);
      return;
    }
    Navigator.of(context).pop(intent);
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('New briefing')),
    body: SafeArea(
      child: SingleChildScrollView(
        padding: const EdgeInsets.all(24),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            TextField(
              controller: _title,
              textInputAction: TextInputAction.next,
              decoration: const InputDecoration(
                labelText: 'Title',
                border: OutlineInputBorder(),
              ),
            ),
            const SizedBox(height: 16),
            TextField(
              controller: _source,
              maxLines: 8,
              minLines: 4,
              decoration: const InputDecoration(
                labelText: 'Text to brief',
                alignLabelWithHint: true,
                border: OutlineInputBorder(),
              ),
            ),
            const SizedBox(height: 16),
            TextField(
              controller: _instructions,
              maxLines: 3,
              minLines: 2,
              decoration: const InputDecoration(
                labelText: 'Instructions (optional)',
                hintText: 'e.g. Condense into a short spoken briefing.',
                alignLabelWithHint: true,
                border: OutlineInputBorder(),
              ),
            ),
            const SizedBox(height: 8),
            SwitchListTile(
              contentPadding: EdgeInsets.zero,
              title: const Text('Also generate audio'),
              subtitle: Text(widget.catalog.speechModel),
              value: _withAudio,
              onChanged: (value) => setState(() => _withAudio = value),
            ),
            const SizedBox(height: 8),
            Text(
              'Rewrite: ${widget.catalog.textModel} · Voice: ${widget.catalog.voice}',
              style: Theme.of(context).textTheme.bodySmall,
            ),
            if (_error != null) ...[
              const SizedBox(height: 16),
              Text(
                _error!,
                style: TextStyle(color: Theme.of(context).colorScheme.error),
              ),
            ],
            const SizedBox(height: 24),
            SizedBox(
              width: double.infinity,
              child: FilledButton(
                onPressed: _submit,
                child: const Text('Submit briefing'),
              ),
            ),
          ],
        ),
      ),
    ),
  );
}
