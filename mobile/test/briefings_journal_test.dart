import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:prosody/data/briefings_journal.dart';
import 'package:prosody/data/briefings_models.dart';

void main() {
  late Directory root;
  late BriefingsJournal journal;
  const workspace = 'w';
  const person = 'p';

  setUp(() async {
    root = await Directory.systemTemp.createTemp('prosody-journal-test');
    journal = BriefingsJournal(root);
  });
  tearDown(() async {
    if (await root.exists()) await root.delete(recursive: true);
  });

  BriefingEntry entry(String id, {int positionMs = 0}) => BriefingEntry(
    resourceId: id,
    title: 'Brief $id',
    submittedAt: DateTime.utc(2026, 12, 18),
    positionMs: positionMs,
  );

  test('server membership replaces the snapshot and only matching audio keeps progress', () async {
    final item = entry('a')
        .copyWith(audioSha256: 'a' * 64, audioPublishedAt: DateTime.utc(2026));
    await journal.add(workspace, person, entry('removed'));
    await journal.add(
      workspace,
      person,
      item.copyWith(positionMs: 3300, completed: true),
    );
    final refreshed = await journal.syncInbox(workspace, person, [item]);
    expect(refreshed.single.positionMs, 3300);
    expect(refreshed.single.completed, isTrue);
    await journal.syncInbox(workspace, person, [
      item.copyWith(audioSha256: 'b' * 64),
    ]);
    final changed = (await journal.load(workspace, person)).single;
    expect(changed.completed, isFalse);
    expect(changed.positionMs, 0);
    await journal.syncInbox(workspace, person, []);
    expect(await journal.load(workspace, person), isEmpty);
  });

  test('late metadata and progress cannot replace a new rendition', () async {
    final old = entry('a')
        .copyWith(audioSha256: 'a' * 64, audioPublishedAt: DateTime.utc(2026));
    await journal.syncInbox(workspace, person, [old]);
    await journal.syncInbox(workspace, person, [
      old.copyWith(audioSha256: 'b' * 64),
    ]);
    await journal.updatePublished(
      workspace,
      person,
      old.copyWith(audioDurationMs: 9000),
    );
    await journal.saveProgress(
      workspace,
      person,
      'a',
      renditionId: old.audioSha256,
      positionMs: 9000,
      completed: true,
    );
    final saved = (await journal.load(workspace, person)).single;
    expect(saved.audioSha256, 'b' * 64);
    expect(saved.audioDurationMs, isNull);
    expect(saved.positionMs, 0);
    expect(saved.completed, isFalse);
  });

  test('a missing journal is empty, never fabricated', () async {
    expect(await journal.load(workspace, person), isEmpty);
  });

  test('add is newest-first and idempotent by resource id', () async {
    await journal.add(workspace, person, entry('a'));
    await journal.add(workspace, person, entry('b'));
    await journal.add(workspace, person, entry('a'));
    final entries = await journal.load(workspace, person);
    expect(entries.map((e) => e.resourceId), ['b', 'a']);
  });

  test('update replaces observed published state', () async {
    await journal.add(workspace, person, entry('a'));
    final published = entry('a').copyWith(
      audioPublishedAt: DateTime.utc(2026, 12, 18, 2),
      audioSha256: 'd' * 64,
      audioDurationMs: 8000,
    );
    await journal.update(workspace, person, published);
    final loaded = (await journal.load(workspace, person)).single;
    expect(loaded.playable, isTrue);
    expect(loaded.audioDurationMs, 8000);
  });

  test('updatePublished preserves persisted listening progress', () async {
    await journal.add(
      workspace,
      person,
      entry('a').copyWith(audioSha256: 'd' * 64),
    );
    await journal.saveProgress(
      workspace,
      person,
      'a',
      renditionId: 'd' * 64,
      positionMs: 4200,
      completed: false,
    );
    // A refresh observes newly published state but must not clobber progress.
    final published = entry('a').copyWith(
      title: 'Renamed',
      audioPublishedAt: DateTime.utc(2026, 12, 18, 2),
      audioSha256: 'd' * 64,
      audioDurationMs: 8000,
    );
    await journal.updatePublished(workspace, person, published);
    final loaded = (await journal.load(workspace, person)).single;
    expect(loaded.positionMs, 4200);
    expect(loaded.playable, isTrue);
    expect(loaded.title, 'Renamed');
  });

  test('saveProgress persists local listening position', () async {
    await journal.add(workspace, person, entry('a'));
    await journal.saveProgress(
      workspace,
      person,
      'a',
      renditionId: null,
      positionMs: 4200,
      completed: false,
    );
    expect((await journal.load(workspace, person)).single.positionMs, 4200);
  });

  test('journals are scoped per workspace/person', () async {
    await journal.add(workspace, person, entry('a'));
    expect(await journal.load('other', person), isEmpty);
  });

  test('audio is cached privately by hash and cleared on sign-out', () async {
    final sha = 'e' * 64;
    final file = await journal.writeAudio(sha, [1, 2, 3]);
    expect(await file.exists(), isTrue);
    expect(file.path, endsWith('$sha.mp3'));
    expect(journal.audioFile(sha).path, file.path);
    await journal.clearAudio();
    expect(await file.exists(), isFalse);
  });

  test('a corrupt journal is a visible refusal', () async {
    await root.create(recursive: true);
    final file = File('${root.path}/briefings-$workspace.$person.json');
    await file.writeAsString('not json');
    await expectLater(
      journal.load(workspace, person),
      throwsA(isA<FormatException>()),
    );
  });
}
