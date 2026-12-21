import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';
import 'package:path_provider/path_provider.dart';

import '../models/models.dart';
import '../providers/providers.dart';
import '../theme.dart';
import '../utils/set_metadata.dart';
import '../widgets/common.dart';
import '../widgets/export_menu.dart';
import '../widgets/ai_ask_button.dart';
import '../widgets/long_date.dart';
import '../widgets/markdown_text.dart';
import '../widgets/linkified_text.dart';
import 'record_bar_speed_screen.dart';

/// One assigned program, session by session - the screen a member actually uses
/// in the gym.
///
/// Every load shown was computed server-side from this member's current 1RMs, so
/// after logging a set the whole assignment is re-fetched rather than patched
/// locally: there is no derived state on the client to keep in sync.
class SessionScreen extends ConsumerWidget {
  final String assignmentId;

  const SessionScreen({super.key, required this.assignmentId});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final t = ref.watch(tProvider);
    final locale = ref.watch(localeProvider);
    final detail = ref.watch(assignmentProvider(assignmentId));
    // The subscriptions the caller may spend. Empty while they load, and
    // empty for a member with none - the reading button then asks with the
    // default and the API answers 428 if there isn't one.
    final connections = ref.watch(aiConnectionsProvider).valueOrNull ?? const <AiConnection>[];

    return Scaffold(
      appBar: AppBar(
        title: Text(detail.valueOrNull?.assignment.programName ?? t('nav.training')),
        actions: [
          // The block with this member's feedback on it. Offered to whoever
          // may open the screen: the member sends it to their coach, and the
          // coach exports their athlete's block to read away from the app.
          if (detail.valueOrNull != null)
            _AssignmentExport(
              assignmentId: assignmentId,
              programName: detail.valueOrNull!.assignment.programName,
              tooltip: t('session.exportBlock'),
            ),
        ],
      ),
      body: detail.when(
        loading: () => const Center(child: CircularProgressIndicator()),
        error: (error, _) => SfErrorState(
          message: ref.read(tErrorProvider)(error),
          retryLabel: t('common.back'),
          onRetry: () => ref.invalidate(assignmentProvider(assignmentId)),
        ),
        data: (data) {
          return RefreshIndicator(
            onRefresh: () async => ref.invalidate(assignmentProvider(assignmentId)),
            child: ListView(
              physics: const AlwaysScrollableScrollPhysics(),
              padding: const EdgeInsets.all(16),
              children: [
                if (data.assignment.note.isNotEmpty)
                  Card(
                    child: Padding(padding: const EdgeInsets.all(14), child: Text(data.assignment.note)),
                  ),

                // The one thing that blocks a session: without a max, the sets
                // that resolve against it have no weight to show.
                if (data.missingOneRms.isNotEmpty)
                  Card(
                    color: Theme.of(context).colorScheme.errorContainer,
                    child: Padding(
                      padding: const EdgeInsets.all(14),
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(t('session.missingOneRmsList', {
                            'list': data.missingOneRms.map((e) => e.label(locale)).join(', '),
                          })),
                          const SizedBox(height: 8),
                          FilledButton(
                            onPressed: () => context.push('/one-rms'),
                            child: Text(t('session.setMyOneRms')),
                          ),
                        ],
                      ),
                    ),
                  ),

                // Grouped by week, because that is the unit a week's work is
                // discussed in: one export per week, and its sessions under
                // it. The same grouping the exports use server-side.
                for (final week in _weeksOf(data.days)) ...[
                  Padding(
                    padding: const EdgeInsets.fromLTRB(4, 16, 4, 4),
                    child: Row(
                      children: [
                        Expanded(
                          child: Text(
                            t('programs.week', {'week': '${week.number}'}),
                            style: Theme.of(context).textTheme.titleMedium,
                          ),
                        ),
                        _AssignmentExport(
                          assignmentId: assignmentId,
                          programName: data.assignment.programName,
                          week: week.number,
                          tooltip: t('session.exportWeek'),
                        ),
                      ],
                    ),
                  ),
                  for (final day in week.days)
                    _DayCard(
                      day: day,
                      assignmentId: assignmentId,
                      programName: data.assignment.programName,
                      feedback: data.feedback[day.id] ?? const [],
                      connections: connections,
                      initiallyExpanded: week == _weeksOf(data.days).first && day == week.days.first,
                    ),
                ],
              ],
            ),
          );
        },
      ),
    );
  }
}

/// The sessions grouped by week, in order.
///
/// The same grouping the API's exports use (programsheet.Weeks): a week number
/// can be skipped by an imported spreadsheet, so the weeks are read off the
/// sessions rather than assumed contiguous.
List<({int number, List<ProgramDay> days})> _weeksOf(List<ProgramDay> days) {
  final byNumber = <int, List<ProgramDay>>{};
  for (final day in days) {
    byNumber.putIfAbsent(day.week, () => []).add(day);
  }
  final numbers = byNumber.keys.toList()..sort();
  return [for (final number in numbers) (number: number, days: byNumber[number]!)];
}

/// Exports an assigned block - or one week of it, or one session - with the
/// member's feedback.
class _AssignmentExport extends ConsumerStatefulWidget {
  final String assignmentId;
  final String programName;
  final int week;

  /// The session to export on its own. Empty for a whole week or block.
  final String dayId;

  /// Its day number, which is what makes the file tell one session from
  /// another once it is in a downloads folder.
  final int day;
  final String tooltip;

  const _AssignmentExport({
    required this.assignmentId,
    required this.programName,
    required this.tooltip,
    this.week = 0,
    this.dayId = '',
    this.day = 0,
  });

  @override
  ConsumerState<_AssignmentExport> createState() => _AssignmentExportState();
}

class _AssignmentExportState extends ConsumerState<_AssignmentExport> {
  bool _busy = false;

  Future<void> _export(ExportFormat format) async {
    setState(() => _busy = true);
    try {
      final directory = await getApplicationDocumentsDirectory();
      final name = [
        _safeFileName(widget.programName),
        if (widget.week > 0) 'w${widget.week}',
        if (widget.day > 0) 'd${widget.day}',
      ].join('-');

      final path = await ref.read(apiProvider).downloadAssignment(
            widget.assignmentId,
            directory: directory.path,
            fileName: '$name.${format.extension}',
            format: format.extension,
            week: widget.week,
            dayId: widget.dayId,
            locale: ref.read(localeProvider),
          );
      if (mounted) await openExported(context, ref, path);
    } catch (error) {
      if (mounted) {
        ScaffoldMessenger.of(context)
            .showSnackBar(SnackBar(content: Text(ref.read(tErrorProvider)(error))));
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    return SfExportButton(busy: _busy, onExport: _export, tooltip: widget.tooltip);
  }
}

/// Keeps a program's name usable as a filename, since it is whatever somebody
/// typed.
String _safeFileName(String name) {
  final cleaned = name.replaceAll(RegExp(r'[^A-Za-z0-9 _-]'), '').trim().replaceAll(' ', '-');
  return cleaned.isEmpty ? 'program' : cleaned;
}

class _DayCard extends ConsumerWidget {
  final ProgramDay day;
  final String assignmentId;
  final String programName;
  /// Every reading of this session, newest first.
  final List<SessionFeedback> feedback;
  /// The subscriptions the caller may spend, so the reading button can ask
  /// which one pays when there is more than one.
  final List<AiConnection> connections;
  final bool initiallyExpanded;

  const _DayCard({
    required this.day,
    required this.assignmentId,
    required this.programName,
    required this.feedback,
    required this.connections,
    required this.initiallyExpanded,
  });

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final t = ref.watch(tProvider);
    final locale = ref.watch(localeProvider);
    final done = day.doneCount;
    final allDone = day.sets.isNotEmpty && done == day.sets.length;

    return Card(
      child: ExpansionTile(
        initiallyExpanded: initiallyExpanded,
        shape: const Border(),
        title: Row(
          children: [
            Expanded(
              // The session's own name follows the numbers when it has one:
              // it was saved and then shown nowhere, so a titled session
              // looked exactly like an untitled one.
              child: Text.rich(
                TextSpan(children: [
                  TextSpan(
                    text: '${t('programs.week', {'week': '${day.week}'})} · ${t('programs.day', {'day': '${day.day}'})}',
                  ),
                  if (day.name.isNotEmpty)
                    TextSpan(
                      text: ' · ${day.name}',
                      style: TextStyle(color: AppColors.of(context).textMuted, fontWeight: FontWeight.w500),
                    ),
                ]),
                style: Theme.of(context).textTheme.titleMedium,
              ),
            ),
            // One session on its own, beside the week's own export: a
            // session is what gets discussed the evening it was trained, and
            // sending a whole block to say one thing about one day is why
            // nobody sends it.
            _AssignmentExport(
              assignmentId: assignmentId,
              programName: programName,
              week: day.week,
              dayId: day.id,
              day: day.day,
              tooltip: t('session.exportSession'),
            ),
            // The whole session in one tap, on the right of the panel. It sits
            // in the title rather than in `trailing`, which the expand arrow
            // already owns.
            _DoneToggle(
              done: allDone,
              tooltip: allDone ? t('session.markDayUndone') : t('session.markDayDone'),
              onPressed: () => _setDayDone(context, ref, !allDone),
            ),
            const SizedBox(width: 4),
          ],
        ),
        subtitle: Text(t('session.progress', {'done': '$done', 'total': '${day.sets.length}'})),
        children: [
          for (final set in day.sets)
            _SetTile(set: set, assignmentId: assignmentId, locale: locale),
          _SessionFeedback(
            assignmentId: assignmentId,
            dayId: day.id,
            ready: allDone,
            feedback: feedback,
            connections: connections,
          ),
        ],
      ),
    );
  }

  Future<void> _setDayDone(BuildContext context, WidgetRef ref, bool done) async {
    final messenger = ScaffoldMessenger.of(context);
    try {
      await ref.read(apiProvider).setDayDone(assignmentId, day.id, done);
      ref.invalidate(assignmentProvider(assignmentId));
    } catch (error) {
      messenger.showSnackBar(SnackBar(content: Text(ref.read(tErrorProvider)(error))));
    }
  }
}

/// What the AI made of the session, and the button that asks for it.
///
/// The button is off until every set is logged, the way Strava will not
/// analyse an activity that is still recording: a reading of three sets out
/// of eight is a reading of a session that did not happen that way, and a
/// member would take it for a verdict on their training rather than on an
/// unfinished record of it.
///
/// Once asked for it is kept - by the member, by their coach, and in the
/// exports. Deleting it is how you ask for another.
class _SessionFeedback extends ConsumerStatefulWidget {
  final String assignmentId;
  final String dayId;
  final bool ready;
  final List<SessionFeedback> feedback;
  final List<AiConnection> connections;

  const _SessionFeedback({
    required this.assignmentId,
    required this.dayId,
    required this.ready,
    required this.feedback,
    required this.connections,
  });

  @override
  ConsumerState<_SessionFeedback> createState() => _SessionFeedbackState();
}

class _SessionFeedbackState extends ConsumerState<_SessionFeedback> {
  bool _busy = false;
  String _error = '';

  Future<void> _run(Future<void> Function() action) async {
    setState(() {
      _busy = true;
      _error = '';
    });
    try {
      await action();
      ref.invalidate(assignmentProvider(widget.assignmentId));
    } catch (error) {
      if (mounted) setState(() => _error = ref.read(tErrorProvider)(error));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  /// Deleting a reading asks first: it cost money, and it does not come back.
  Future<void> _confirmDelete(SessionFeedback reading) async {
    final t = ref.read(tProvider);
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: Text(t('ai.deleteFeedback')),
        content: Text(t('ai.deleteFeedbackConfirm')),
        actions: [
          TextButton(
              onPressed: () => Navigator.of(context).pop(false), child: Text(t('common.cancel'))),
          FilledButton(
              onPressed: () => Navigator.of(context).pop(true), child: Text(t('common.delete'))),
        ],
      ),
    );
    if (confirmed != true) return;

    await _run(() => ref
        .read(apiProvider)
        .deleteSessionFeedback(widget.assignmentId, widget.dayId, reading.id));
  }

  @override
  Widget build(BuildContext context) {
    final t = ref.watch(tProvider);
    final locale = ref.watch(localeProvider);
    final colors = AppColors.of(context);
    final small = Theme.of(context).textTheme.bodySmall;
    final feedback = widget.feedback;

    return Container(
      width: double.infinity,
      margin: const EdgeInsets.fromLTRB(12, 4, 12, 12),
      padding: const EdgeInsets.all(12),
      decoration: BoxDecoration(
        color: colors.backgroundMuted,
        border: Border.all(color: colors.border),
        borderRadius: BorderRadius.circular(10),
      ),
      child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
        Row(children: [
          Icon(Icons.auto_awesome_outlined, size: 18, color: colors.textMuted),
          const SizedBox(width: 6),
          Expanded(
            child: Text(t('session.aiFeedback'),
                style: const TextStyle(fontWeight: FontWeight.w600)),
          ),
          // Still offered with readings already there: a second opinion from
          // a bigger model, or a coach's reading beside their athlete's, are
          // things to add rather than things to replace.
          AiAskButton(
            connections: widget.connections,
            busy: _busy,
            disabled: !widget.ready,
            label: feedback.isEmpty ? t('session.aiFeedback') : t('session.aiFeedbackAgain'),
            tooltip:
                widget.ready ? t('session.aiFeedbackHelp') : t('session.aiFeedbackLocked'),
            onAsk: (connectionId) => _run(() async => ref
                .read(apiProvider)
                .generateSessionFeedback(widget.assignmentId, widget.dayId, locale,
                    connectionId: connectionId)),
          ),
        ]),
        if (feedback.isEmpty && !widget.ready) ...[
          const SizedBox(height: 6),
          Text(t('session.aiFeedbackLocked'), style: small),
        ],
        for (final reading in feedback) ...[
          const SizedBox(height: 8),
          Container(
            width: double.infinity,
            padding: const EdgeInsets.all(10),
            decoration: BoxDecoration(
              color: colors.surface,
              border: Border.all(color: colors.border),
              borderRadius: BorderRadius.circular(8),
            ),
            child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
              Row(children: [
                Expanded(child: MarkdownText(reading.content)),
                IconButton(
                  onPressed: _busy ? null : () => _confirmDelete(reading),
                  tooltip: t('ai.deleteFeedback'),
                  icon: const Icon(Icons.delete_outline, size: 20),
                  visualDensity: VisualDensity.compact,
                ),
              ]),
              // Who generated it and when, in the corner of the reading it
              // belongs to: with several on one session, that is how two
              // that disagree are told apart.
              Align(
                alignment: AlignmentDirectional.centerEnd,
                child: Text(
                  t('ai.generatedBy', {
                    'connection': reading.credited,
                    'date': longDate(locale, reading.createdAt),
                  }),
                  style: small?.copyWith(fontStyle: FontStyle.italic),
                ),
              ),
            ]),
          ),
        ],
        if (_error.isNotEmpty)
          Padding(
            padding: const EdgeInsets.only(top: 6),
            child: Text(_error, style: TextStyle(color: colors.danger)),
          ),
      ]),
    );
  }
}

/// Done, or not done.
///
/// Green when the set (or the session) is finished, red when it is not, and it
/// flips on tap - the two states a member is ever in while running a program.
/// There is no third state to clear back to: a set they have not done yet is
/// simply not done.
class _DoneToggle extends StatelessWidget {
  final bool done;
  final String tooltip;
  final VoidCallback? onPressed;

  const _DoneToggle({required this.done, required this.tooltip, this.onPressed});

  @override
  Widget build(BuildContext context) {
    final colors = AppColors.of(context);
    final ink = done ? colors.success : colors.danger;

    return IconButton(
      icon: Icon(done ? Icons.check_circle : Icons.cancel_outlined),
      color: ink,
      iconSize: 22,
      visualDensity: VisualDensity.compact,
      tooltip: tooltip,
      onPressed: onPressed,
    );
  }
}

/// The perceived-RPE values on offer: whole points up to 6, then half points
/// to 10 - the half-point precision only starts where the hard sets are.
const _perceivedRpe = [1.0, 2.0, 3.0, 4.0, 5.0, 6.0, 6.5, 7.0, 7.5, 8.0, 8.5, 9.0, 9.5, 10.0];

/// The three lifts the bar-speed engine reads.
const _barSpeedLifts = {'squat', 'bench', 'deadlift'};

/// Which bar-speed movement a set maps to, or null when it is not one of the
/// three the engine reads (an accessory, a bodyweight move - the record button
/// then stays off). The 1RM reference is the clean signal: a squat variation is
/// programmed off the squat, so its reference is "squat". The slug is a fallback
/// for a main lift whose reference did not come through.
String? _barSpeedMovement(ProgramSet set) {
  if (set.isBodyweight) return null;
  final ref = set.exerciseOneRmRef.trim().toLowerCase();
  if (_barSpeedLifts.contains(ref)) return ref;
  final slug = set.exerciseSlug.toLowerCase();
  if (slug.contains('squat')) return 'squat';
  if (slug.contains('bench')) return 'bench';
  if (slug.contains('dead')) return 'deadlift';
  return null;
}

class _SetTile extends ConsumerWidget {
  final ProgramSet set;
  final String assignmentId;
  final String locale;

  const _SetTile({required this.set, required this.assignmentId, required this.locale});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final t = ref.watch(tProvider);
    final scheme = Theme.of(context).colorScheme;
    final logged = set.log?.done == true;

    // The sensor record button, for a main lift on a phone that can capture: it
    // opens the recorder with this lift and its prescribed load already filled.
    final movement = _barSpeedMovement(set);
    final canCapture = ref.watch(barSpeedCaptureAvailableProvider).valueOrNull ?? false;

    // What was actually done, and what the row reads because of it: a logged
    // rep count and a logged load stand in for the ones the program asked for.
    final usedLoad = set.log?.actualLoad;
    final usedReps = set.log?.actualReps;
    final onTheBar = usedLoad ?? (set.loadKnown && set.roundedLoad > 0 ? set.roundedLoad : null);
    final reps = usedReps ?? set.reps;
    final logStyle = TextStyle(color: AppColors.of(context).success, fontWeight: FontWeight.w600);

    // The plan is not lost when the row shows what was done: it moves into a
    // long-press, the way the web keeps it in the cell's tooltip.
    final planned = [
      if (usedReps != null)
        set.reps > 0
            ? t('session.loggedRepsPlanned', {'value': '${set.reps}'})
            : t('session.loggedReps'),
      if (usedLoad != null)
        set.loadKnown && set.roundedLoad > 0
            ? t('session.loggedLoadPlanned', {'value': '${_fmt(set.roundedLoad)} ${t('common.kg')}'})
            : t('session.loggedLoad'),
    ];

    return ListTile(
      dense: true,
      tileColor: logged ? scheme.primaryContainer.withValues(alpha: 0.25) : null,
      title: Row(
        children: [
          Expanded(
            child: Wrap(
              crossAxisAlignment: WrapCrossAlignment.center,
              spacing: 6,
              children: [
                Text(set.label(locale)),
                // How the set was run, when it was run without a belt. The
                // switch that answers it lives in the log sheet.
                if (set.log?.beltless == true) const _BeltlessBadge(),
              ],
            ),
          ),
          _LoadLabel(set: set),
        ],
      ),
      subtitle: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          // The movement note may carry a form-check or demo link (often pasted
          // from the imported program), shown under the exercise name as the web
          // does: tappable, with a play button for a recognised video.
          if (set.notes.isNotEmpty)
            Padding(
              padding: const EdgeInsets.only(bottom: 2),
              child: LinkifiedText(
                set.notes,
                style: Theme.of(context).textTheme.bodySmall,
                openVideoInScreen: true,
                baseUrl: ref.read(apiProvider).client.apiUrl,
              ),
            ),
          // The reps and "on the bar" both read as what happened when there
          // is a log: a set logged at 3 reps and 130 kg next to "5 × 122.5"
          // describes a session nobody did. The colour is what says which of
          // the two you are looking at.
          Tooltip(
            message: planned.join('\n'),
            triggerMode: planned.isEmpty ? TooltipTriggerMode.manual : TooltipTriggerMode.longPress,
            child: Text.rich(TextSpan(children: [
              TextSpan(text: '$reps', style: usedReps != null ? logStyle : null),
              TextSpan(
                text: ' × ${t('session.rpe')} ${set.rpe?.toStringAsFixed(set.rpe! % 1 == 0 ? 0 : 1) ?? t('common.unknown')}'
                    '${set.loadKnown && set.computedPercentage > 0 ? ' · ${set.computedPercentage.toStringAsFixed(0)}%' : ''}',
              ),
              if (onTheBar != null) ...[
                TextSpan(text: ' · ${t('session.onTheBar')} '),
                TextSpan(
                  text: '${_fmt(onTheBar)}${t('common.kg')}',
                  style: usedLoad != null ? logStyle : null,
                ),
              ],
            ])),
          ),
          // The comment and the estimated 1RM, under the set, the same line the
          // web shows: the e1RM is worked out on the server from the RPE on this
          // set (or a previous one today), and it is what the next set's load is
          // resolved against. Shown here so the member sees it without opening
          // the log.
          if (set.log?.comment.isNotEmpty == true || (set.log?.e1rm ?? 0) > 0)
            Builder(builder: (context) {
              final style = Theme.of(context).textTheme.bodySmall;
              final hasComment = set.log?.comment.isNotEmpty == true;
              final hasE1rm = (set.log?.e1rm ?? 0) > 0;
              final e1rm = hasE1rm
                  ? '${hasComment ? ' · ' : ''}${t('session.e1rm')} ${_fmt(set.log!.e1rm)} ${t('common.kg')}'
                  : '';
              if (!hasComment) return Text(e1rm, style: style);
              // The comment may hold a form-check video link: keep it tappable,
              // and - web parity - offer a play button that opens it on its own
              // screen. The e1RM trails on the same line as before.
              return Wrap(
                crossAxisAlignment: WrapCrossAlignment.center,
                children: [
                  LinkifiedText(
                    '“${set.log!.comment}”',
                    style: style,
                    openVideoInScreen: true,
                    baseUrl: ref.read(apiProvider).client.apiUrl,
                  ),
                  if (hasE1rm) Text(e1rm, style: style),
                ],
              );
            }),
        ],
      ),
      trailing: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          // Pick how the set actually felt and it saves there and then, and
          // the rest of the session is re-resolved against the max that effort
          // demonstrates.
          _PerceivedRpe(set: set, assignmentId: assignmentId),
          // Record this set's bar speed from the connected sensor, pre-filled
          // with the lift and the load on the bar.
          if (canCapture && movement != null)
            IconButton(
              icon: const Icon(Icons.speed),
              iconSize: 20,
              tooltip: t('session.recordBarSpeed'),
              visualDensity: VisualDensity.compact,
              onPressed: () => _openRecord(context, ref, movement),
            ),
          // Done or not done, and nothing else: the two states a set is in
          // while a session is being run.
          _DoneToggle(
            done: logged,
            tooltip: logged ? t('session.markUndone') : t('session.markDone'),
            onPressed: () => _setDone(context, ref, !logged),
          ),
          // Everything the two controls above do not carry: the reps and the
          // weight when they differed from the prescription, and a note.
          IconButton(
            icon: const Icon(Icons.edit_note),
            tooltip: t('session.log'),
            visualDensity: VisualDensity.compact,
            onPressed: () => _openLogSheet(context, ref),
          ),
        ],
      ),
    );
  }

  /// Ticks this set off, or puts it back.
  ///
  /// The API replaces a set's log wholesale, so the flag has to travel with
  /// whatever else was already logged: ticking a set off must not delete the
  /// RPE the member picked for it.
  Future<void> _setDone(BuildContext context, WidgetRef ref, bool done) async {
    final messenger = ScaffoldMessenger.of(context);
    final log = set.log;
    try {
      await ref.read(apiProvider).logSet(
            assignmentId,
            set.id,
            actualReps: log?.actualReps,
            actualRpe: log?.actualRpe,
            actualLoad: log?.actualLoad,
            beltless: log?.beltless ?? false,
            comment: log?.comment ?? '',
            done: done,
          );
      ref.invalidate(assignmentProvider(assignmentId));
    } catch (error) {
      messenger.showSnackBar(SnackBar(content: Text(ref.read(tErrorProvider)(error))));
    }
  }

  Future<void> _openLogSheet(BuildContext context, WidgetRef ref) async {
    final saved = await showModalBottomSheet<bool>(
      context: context,
      isScrollControlled: true,
      builder: (context) => Padding(
        padding: EdgeInsets.only(bottom: MediaQuery.of(context).viewInsets.bottom),
        child: _LogSheet(set: set, assignmentId: assignmentId, locale: locale),
      ),
    );
    if (saved == true) ref.invalidate(assignmentProvider(assignmentId));
  }

  /// Opens the recorder for this set, with the lift it maps to and the load on
  /// the bar already filled - the member confirms or changes both, then records.
  /// Prefers a logged load over the prescription, since that is what was lifted.
  Future<void> _openRecord(BuildContext context, WidgetRef ref, String movement) async {
    final load = set.log?.actualLoad ?? (set.loadKnown && set.roundedLoad > 0 ? set.roundedLoad : 0.0);
    // Pre-fill the set-type and tempo tags from the prescription - the exercise
    // name and the coach's notes, where a "paused", "2CT" or "3:3:0" cue lives.
    // The member confirms or overrides them on the record screen.
    final cues = [set.exerciseSlug, ...set.exerciseLabels.values, set.notes].join(' ');
    await showRecordSetSheet(
      context,
      initialMovement: movement,
      initialLoad: load,
      // Opened from this set: a recorded set writes its reps, load and
      // measured RPE straight back here.
      assignmentId: assignmentId,
      setId: set.id,
      initialSetType: detectSetType(cues),
      initialTempoVariation: detectTempoVariation(cues),
    );
    // The recording may have logged the set; refresh so the tile shows it.
    ref.invalidate(assignmentProvider(assignmentId));
  }
}

/// The prescribed weight, or the "?" that means the member hasn't recorded the
/// max it would come from.
class _LoadLabel extends ConsumerWidget {
  final ProgramSet set;

  const _LoadLabel({required this.set});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final t = ref.watch(tProvider);
    final scheme = Theme.of(context).colorScheme;

    if (set.isBodyweight) {
      return Chip(
        label: Text(t('session.bodyweight'), style: const TextStyle(fontSize: 11)),
        visualDensity: VisualDensity.compact,
        padding: EdgeInsets.zero,
      );
    }
    if (!set.loadKnown) {
      return Tooltip(
        message: t('session.missingOneRm'),
        child: Text(t('common.unknown'),
            style: TextStyle(color: scheme.error, fontWeight: FontWeight.bold, fontSize: 16)),
      );
    }
    final load = Text(
      '${_fmt(set.load)} ${t('common.kg')}',
      style: TextStyle(color: scheme.primary, fontWeight: FontWeight.bold, fontSize: 16),
    );
    if (!set.autoregulated) {
      // Not re-resolved from today's effort: say the recorded 1RM it came from,
      // the way the web's tooltip does, so a long-press explains the weight.
      if (set.oneRm > 0) {
        return Tooltip(
          message: t('session.from1rm', {
            'lift': set.exerciseOneRmRef.isNotEmpty ? set.exerciseOneRmRef : set.exerciseSlug,
            'value': _fmt(set.oneRm),
          }),
          child: load,
        );
      }
      return load;
    }

    // A load that moved because of what was just lifted has to say so, or the
    // weight looks like it changed on its own.
    return Tooltip(
      message: t('session.fromTodaysE1rm', {'value': _fmt(set.oneRm)}),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          Icon(Icons.autorenew, size: 14, color: scheme.primary),
          const SizedBox(width: 3),
          load,
        ],
      ),
    );
  }
}

/// A sign on a set that was run without a belt.
///
/// Not a control: the switch that sets it is in the log sheet. Here it says
/// how the set was run, to the athlete and to the coach reading it back.
class _BeltlessBadge extends ConsumerWidget {
  const _BeltlessBadge();

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final colors = AppColors.of(context);
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 2),
      decoration: BoxDecoration(
        borderRadius: BorderRadius.circular(999),
        color: colors.warning.withValues(alpha: 0.18),
      ),
      child: Text(
        ref.watch(tProvider)('session.beltless'),
        style: TextStyle(
          fontSize: 10,
          fontWeight: FontWeight.w700,
          letterSpacing: 0.3,
          color: colors.warning,
        ),
      ),
    );
  }
}

/// The perceived RPE, saved the moment it is picked.
///
/// The API replaces a set's log wholesale, so this carries whatever else was
/// already logged with it - otherwise choosing "8" would quietly delete the
/// note the member left and the weight they typed.
class _PerceivedRpe extends ConsumerStatefulWidget {
  final ProgramSet set;
  final String assignmentId;

  const _PerceivedRpe({required this.set, required this.assignmentId});

  @override
  ConsumerState<_PerceivedRpe> createState() => _PerceivedRpeState();
}

class _PerceivedRpeState extends ConsumerState<_PerceivedRpe> {
  bool _busy = false;

  Future<void> _pick(double value) async {
    final log = widget.set.log;
    setState(() => _busy = true);
    try {
      await ref.read(apiProvider).logSet(
            widget.assignmentId,
            widget.set.id,
            actualReps: log?.actualReps,
            actualRpe: value,
            actualLoad: log?.actualLoad,
            beltless: log?.beltless ?? false,
            comment: log?.comment ?? '',
            // Saying how a set felt is also saying you did it: nobody rates a
            // set they have not run.
            done: true,
          );
      ref.invalidate(assignmentProvider(widget.assignmentId));
    } catch (error) {
      if (mounted) {
        ScaffoldMessenger.of(context)
            .showSnackBar(SnackBar(content: Text(ref.read(tErrorProvider)(error))));
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final t = ref.watch(tProvider);
    final current = widget.set.log?.actualRpe;

    if (_busy) {
      return const SizedBox(width: 42, height: 18, child: Center(
        child: SizedBox(width: 14, height: 14, child: CircularProgressIndicator(strokeWidth: 2)),
      ));
    }

    return DropdownButton<double>(
      value: _perceivedRpe.contains(current) ? current : null,
      hint: Text(t('session.rpePlaceholder'), style: const TextStyle(fontSize: 12)),
      underline: const SizedBox.shrink(),
      isDense: true,
      items: [
        for (final value in _perceivedRpe)
          DropdownMenuItem(value: value, child: Text(_fmt(value), style: const TextStyle(fontSize: 13))),
      ],
      onChanged: (value) => value == null ? null : _pick(value),
    );
  }
}

/// The log form: what was actually done, the RPE it felt like, and a comment for
/// the coach. Reps and RPE pre-fill from the prescription, since the common
/// case is "did what was asked".
///
/// The load does not. A pre-filled weight is saved as if it had been typed the
/// moment the set is ticked off, so every set came back claiming a load the
/// member never entered - and the row then shows it as the weight they used.
/// The prescription is offered as the field's hint instead: visible, and not a
/// value.
class _LogSheet extends ConsumerStatefulWidget {
  final ProgramSet set;
  final String assignmentId;
  final String locale;

  const _LogSheet({required this.set, required this.assignmentId, required this.locale});

  @override
  ConsumerState<_LogSheet> createState() => _LogSheetState();
}

class _LogSheetState extends ConsumerState<_LogSheet> {
  late final TextEditingController _reps;
  late final TextEditingController _rpe;
  late final TextEditingController _load;
  late final TextEditingController _comment;
  late bool _beltless;
  bool _busy = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    final log = widget.set.log;
    _reps = TextEditingController(text: '${log?.actualReps ?? widget.set.reps}');
    _rpe = TextEditingController(
        text: log?.actualRpe != null ? _fmt(log!.actualRpe!) : (widget.set.rpe != null ? _fmt(widget.set.rpe!) : ''));
    _load = TextEditingController(text: log?.actualLoad != null ? _fmt(log!.actualLoad!) : '');
    _comment = TextEditingController(text: log?.comment ?? '');
    _beltless = log?.beltless ?? false;
  }

  @override
  void dispose() {
    for (final controller in [_reps, _rpe, _load, _comment]) {
      controller.dispose();
    }
    super.dispose();
  }

  Future<void> _save() async {
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      await ref.read(apiProvider).logSet(
            widget.assignmentId,
            widget.set.id,
            actualReps: int.tryParse(_reps.text.trim()),
            actualRpe: double.tryParse(_rpe.text.trim().replaceAll(',', '.')),
            actualLoad: double.tryParse(_load.text.trim().replaceAll(',', '.')),
            beltless: _beltless,
            comment: _comment.text.trim(),
          );
      if (mounted) Navigator.of(context).pop(true);
    } catch (error) {
      if (mounted) {
        setState(() {
          _error = ref.read(tErrorProvider)(error);
          _busy = false;
        });
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final t = ref.watch(tProvider);
    final log = widget.set.log;

    return Padding(
      padding: const EdgeInsets.all(20),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Text(widget.set.label(widget.locale), style: Theme.of(context).textTheme.titleMedium),
          if (widget.set.loadKnown && widget.set.oneRm > 0)
            Text(
              t('session.from1rm', {
                'lift': widget.set.exerciseOneRmRef.isNotEmpty
                    ? widget.set.exerciseOneRmRef
                    : widget.set.exerciseSlug,
                'value': _fmt(widget.set.oneRm),
              }),
              style: Theme.of(context).textTheme.bodySmall,
            ),
          const SizedBox(height: 16),
          Row(
            children: [
              Expanded(
                child: TextField(
                  controller: _reps,
                  keyboardType: TextInputType.number,
                  decoration: InputDecoration(labelText: t('session.actualReps')),
                ),
              ),
              const SizedBox(width: 10),
              Expanded(
                child: TextField(
                  controller: _rpe,
                  keyboardType: const TextInputType.numberWithOptions(decimal: true),
                  decoration: InputDecoration(labelText: t('session.actualRpe')),
                ),
              ),
              if (!widget.set.isBodyweight) ...[
                const SizedBox(width: 10),
                Expanded(
                  child: TextField(
                    controller: _load,
                    keyboardType: const TextInputType.numberWithOptions(decimal: true),
                    decoration: InputDecoration(
                      labelText: t('session.actualLoad'),
                      hintText: widget.set.loadKnown && widget.set.roundedLoad > 0
                          ? _fmt(widget.set.roundedLoad)
                          : null,
                    ),
                  ),
                ),
              ],
            ],
          ),
          // Only where a belt is the norm: the squat and the deadlift and
          // their variations, which the API reads off the same table the loads
          // come from. A bench is never asked.
          if (widget.set.withBelt)
            SwitchListTile(
              contentPadding: EdgeInsets.zero,
              dense: true,
              title: Text(t('session.beltlessQuestion')),
              value: _beltless,
              onChanged: (value) => setState(() => _beltless = value),
            ),
          const SizedBox(height: 12),
          TextField(
            controller: _comment,
            maxLines: 2,
            decoration: InputDecoration(labelText: t('session.comment')),
          ),
          if (log?.e1rm != null && log!.e1rm > 0) ...[
            const SizedBox(height: 10),
            Text(
              t('session.yourE1rm', {'value': _fmt(log.e1rm)}) +
                  (widget.set.oneRm > 0 && log.e1rm > widget.set.oneRm ? ' ${t('session.beatsMax')}' : ''),
              style: Theme.of(context).textTheme.bodySmall,
            ),
          ],
          if (_error != null) ...[
            const SizedBox(height: 10),
            Text(_error!, style: TextStyle(color: Theme.of(context).colorScheme.error)),
          ],
          const SizedBox(height: 16),
          Row(
            children: [
              const Spacer(),
              TextButton(
                onPressed: _busy ? null : () => Navigator.of(context).pop(false),
                child: Text(t('common.cancel')),
              ),
              const SizedBox(width: 8),
              FilledButton(onPressed: _busy ? null : _save, child: Text(t('session.done'))),
            ],
          ),
        ],
      ),
    );
  }
}

/// Formats a weight without a trailing ".0" - "77.5kg" but "80kg".
String _fmt(double value) =>
    value % 1 == 0 ? value.toStringAsFixed(0) : value.toStringAsFixed(1);
