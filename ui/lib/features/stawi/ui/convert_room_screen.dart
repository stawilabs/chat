import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:material_ui/material_ui.dart';
import 'package:stawi_api/finance_v1.dart' as finance;

import '../../auth/data/current_user_provider.dart';
import '../../rooms/data/detail_panel_providers.dart';
import '../data/stawi_finance_service.dart';
import '../data/stawi_room_service.dart';
import '../domain/stawi_payloads.dart';
import '../domain/template_rules.dart';
import 'agent_picker.dart';
import 'stawi_feedback.dart';

/// Turns a chat room into a Stawi room: the founder picks a constitution
/// template and its rule values, the founders among the room's members and
/// how the room opens, then sends the conversion into the room. Chat prepares
/// the genesis with settlement and posts it as the card founders sign.
class ConvertRoomScreen extends ConsumerStatefulWidget {
  const ConvertRoomScreen({required this.roomId, super.key});

  final String roomId;

  @override
  ConsumerState<ConvertRoomScreen> createState() => _ConvertRoomScreenState();
}

class _ConvertRoomScreenState extends ConsumerState<ConvertRoomScreen> {
  String? _templateId;
  final Map<String, TextEditingController> _rules = {
    for (final rule in templateRules) rule.key: TextEditingController(),
  };
  final Set<String> _founders = {};
  StawiJoinPolicy _joinPolicy = StawiJoinPolicy.private;
  StawiAgentChoice _agent = noStawiAgent;

  /// Whether the agent was offered as a founder: no longer one, they are
  /// chosen again (a DM partner who has written still can be).
  bool _agentAsFounder = false;
  bool _sending = false;

  @override
  void initState() {
    super.initState();
    // The founding quorum is checked against the founders as either changes.
    _rules['founding_quorum']!.addListener(_quorumChanged);
  }

  void _quorumChanged() {
    if (mounted && !_prefilling) setState(() {});
  }

  /// The rules the person typed themselves: never pre-filled over.
  final Set<String> _typed = {};
  bool _prefilling = false;

  /// Pre-fills the founding quorum and minimum active members from the
  /// founders and the template ([prefilledRule]) while the person has not
  /// typed them.
  void _prefill(finance.PolicyTemplate? template) {
    if (template == null) return;
    final governance = template.policy.governance;
    _prefilling = true;
    try {
      for (final key in const ['founding_quorum', 'minimum_active_members']) {
        if (_typed.contains(key)) continue;
        final value = prefilledRule(
          key,
          founders: _founders.length,
          templateFoundingQuorum: governance.foundingQuorum,
          templateMinimumActive: governance.liveness.minimumActiveMembers,
        );
        final controller = _rules[key]!;
        if (value != null && controller.text != value) controller.text = value;
      }
    } finally {
      _prefilling = false;
    }
  }

  @override
  void dispose() {
    _rules['founding_quorum']!.removeListener(_quorumChanged);
    for (final controller in _rules.values) {
      controller.dispose();
    }
    super.dispose();
  }

  /// The agent was chosen as the founder [member], who is not one any
  /// more: the founders could not confirm them now, so they are chosen again.
  void _agentFounderRemoved(RoomSubscriptionInfo member) {
    if (!_agentAsFounder || _agent.profileId != member.profileId) return;
    _agent = noStawiAgent;
    _agentAsFounder = false;
    ScaffoldMessenger.of(context).showSnackBar(
      SnackBar(
        content: Text(
          '${member.name} is no longer a founder; choose the agent again',
        ),
      ),
    );
  }

  Future<void> _submit() async {
    final templateId = _templateId;
    if (templateId == null) return;
    final Map<String, String> ruleValues;
    try {
      ruleValues = ruleValuesFrom({
        for (final e in _rules.entries) e.key: e.value.text,
      });
    } on FormatException catch (e) {
      ScaffoldMessenger.of(context)
          .showSnackBar(SnackBar(content: Text(e.message)));
      return;
    }
    setState(() => _sending = true);
    final sent = await runStawiAction(
      context,
      () => ref
          .read(stawiRoomServiceProvider)
          .convert(
            roomId: widget.roomId,
            templateId: templateId,
            ruleValues: ruleValues,
            founderSubscriptionIds: _founders.toList(),
            joinPolicy: _joinPolicy,
            agentProfileId: _agent.profileId,
          ),
      success: 'Conversion sent; founders will see the genesis to sign',
    );
    if (!mounted) return;
    setState(() => _sending = false);
    if (sent != null) Navigator.of(context).pop(true);
  }

  @override
  Widget build(BuildContext context) {
    final templates = ref.watch(stawiTemplatesProvider);
    final members = ref.watch(roomMembersProvider(widget.roomId));
    final me = ref.watch(currentProfileIdProvider).asData?.value;
    final theme = Theme.of(context);

    final mySubscription = members.asData?.value
        .where((m) => m.profileId != null && m.profileId == me)
        .firstOrNull;
    if (mySubscription != null && !_founders.contains(mySubscription.id)) {
      // The member converting the room is always one of its founders.
      _founders.add(mySubscription.id);
    }
    final template = templates.asData?.value
        .where((t) => t.templateId == _templateId)
        .firstOrNull;
    _prefill(template);
    final quorumProblem = template == null
        ? null
        : foundingQuorumProblem(
            entered: _rules['founding_quorum']!.text,
            templateDefault: template.policy.governance.foundingQuorum,
            founders: _founders.length,
          );
    final canSubmit =
        !_sending &&
        _templateId != null &&
        mySubscription != null &&
        quorumProblem == null;

    return Scaffold(
      appBar: AppBar(title: const Text('Make this a Stawi room')),
      body: ListView(
        padding: const EdgeInsets.all(16),
        children: [
          Text(
            'The room keeps its chat. Its savings, loans and decisions move '
            'on chain once the founders sign the genesis.',
            style: theme.textTheme.bodyMedium,
          ),
          const SizedBox(height: 16),
          Text('Template', style: theme.textTheme.titleMedium),
          templates.when(
            loading: () => const Padding(
              padding: EdgeInsets.all(16),
              child: Center(child: CircularProgressIndicator()),
            ),
            error: (error, _) => ListTile(
              leading: const Icon(Icons.error_outline),
              title: Text(stawiErrorMessage(error)),
              trailing: TextButton(
                onPressed: () => ref.invalidate(stawiTemplatesProvider),
                child: const Text('Retry'),
              ),
            ),
            data: (list) => _TemplatePicker(
              templates: list,
              selected: _templateId,
              onChanged: (id) => setState(() => _templateId = id),
            ),
          ),
          const SizedBox(height: 16),
          ExpansionTile(
            title: const Text('Rules'),
            subtitle: const Text('Leave a rule empty to keep the template’s'),
            children: [
              for (final rule in templateRules)
                Padding(
                  padding: const EdgeInsets.symmetric(vertical: 4),
                  child: _RuleField(
                    rule: rule,
                    controller: _rules[rule.key]!,
                    onTyped: () => _typed.add(rule.key),
                  ),
                ),
            ],
          ),
          const SizedBox(height: 16),
          Text('Founders', style: theme.textTheme.titleMedium),
          members.when(
            loading: () => const LinearProgressIndicator(),
            error: (error, _) => Text(stawiErrorMessage(error)),
            data: (list) => Column(
              children: [
                for (final member in list.where((m) => m.profileId != null))
                  CheckboxListTile(
                    key: Key('founder-${member.id}'),
                    value: _founders.contains(member.id),
                    title: Text(member.name),
                    subtitle: member.id == mySubscription?.id
                        ? const Text('You')
                        : null,
                    onChanged: member.id == mySubscription?.id
                        ? null
                        : (checked) => setState(() {
                            if (checked ?? false) {
                              _founders.add(member.id);
                            } else {
                              _founders.remove(member.id);
                              _agentFounderRemoved(member);
                            }
                          }),
                  ),
              ],
            ),
          ),
          if (quorumProblem != null)
            Padding(
              padding: const EdgeInsets.only(top: 8),
              child: Text(
                quorumProblem,
                key: const Key('founding-quorum-problem'),
                style: theme.textTheme.bodySmall?.copyWith(
                  color: theme.colorScheme.error,
                ),
              ),
            ),
          const SizedBox(height: 16),
          Text('Who can join', style: theme.textTheme.titleMedium),
          SegmentedButton<StawiJoinPolicy>(
            segments: const [
              ButtonSegment(
                value: StawiJoinPolicy.private,
                label: Text('By invitation'),
              ),
              ButtonSegment(
                value: StawiJoinPolicy.public,
                label: Text('Anyone, then admitted'),
              ),
            ],
            selected: {_joinPolicy},
            onSelectionChanged: (s) => setState(() => _joinPolicy = s.first),
          ),
          const SizedBox(height: 16),
          Text('Stawi agent', style: theme.textTheme.titleMedium),
          ListTile(
            key: const Key('stawi-agent'),
            contentPadding: EdgeInsets.zero,
            title: Text(_agent.name),
            subtitle: const Text(
              'Stawi takes a fee from the group\'s interest, fees and '
              'penalties; an agent receives part of it.',
            ),
            trailing: const Icon(Icons.chevron_right),
            enabled: members.hasValue,
            onTap: () async {
              final chosen = await showStawiAgentPicker(
                context,
                roomId: widget.roomId,
                members: members.asData?.value ?? const [],
                founders: Set.of(_founders),
              );
              if (chosen != null && mounted) {
                setState(() {
                  _agent = chosen;
                  _agentAsFounder =
                      members.asData?.value.any(
                        (m) =>
                            _founders.contains(m.id) &&
                            m.profileId == chosen.profileId,
                      ) ??
                      false;
                });
              }
            },
          ),
          const SizedBox(height: 24),
          FilledButton(
            key: const Key('stawi-send-conversion'),
            onPressed: canSubmit ? _submit : null,
            child: Text(_sending ? 'Sending…' : 'Send to the founders'),
          ),
          if (mySubscription == null && members.hasValue)
            Padding(
              padding: const EdgeInsets.only(top: 8),
              child: Text(
                'Only a member of this room can convert it.',
                style: theme.textTheme.bodySmall,
              ),
            ),
        ],
      ),
    );
  }
}

class _TemplatePicker extends StatelessWidget {
  const _TemplatePicker({
    required this.templates,
    required this.selected,
    required this.onChanged,
  });

  final List<finance.PolicyTemplate> templates;
  final String? selected;
  final ValueChanged<String?> onChanged;

  @override
  Widget build(BuildContext context) {
    if (templates.isEmpty) {
      return const ListTile(title: Text('No templates are available'));
    }
    return RadioGroup<String>(
      groupValue: selected,
      onChanged: onChanged,
      child: Column(
        children: [
          for (final t in templates)
            RadioListTile<String>(
              key: Key('template-${t.templateId}'),
              value: t.templateId,
              title: Text(t.name.isNotEmpty ? t.name : t.templateId),
              subtitle: t.description.isNotEmpty ? Text(t.description) : null,
            ),
        ],
      ),
    );
  }
}

class _RuleField extends StatefulWidget {
  const _RuleField({
    required this.rule,
    required this.controller,
    required this.onTyped,
  });

  final TemplateRule rule;
  final TextEditingController controller;

  /// The person set the rule themselves.
  final VoidCallback onTyped;

  @override
  State<_RuleField> createState() => _RuleFieldState();
}

class _RuleFieldState extends State<_RuleField> {
  @override
  Widget build(BuildContext context) {
    final rule = widget.rule;
    if (rule.kind == TemplateRuleKind.choice) {
      final current = widget.controller.text;
      return Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          DropdownButtonFormField<String>(
            initialValue: current.isEmpty ? null : current,
            decoration: InputDecoration(
              labelText: rule.label,
              helperText: rule.help,
            ),
            items: [
              const DropdownMenuItem(
                value: '',
                child: Text('Template default'),
              ),
              for (final c in rule.choices)
                DropdownMenuItem(
                  value: c,
                  child: Text(
                    c == rotationTemplate ? '$c (merry-go-round)' : c,
                  ),
                ),
            ],
            onChanged: (v) {
              widget.onTyped();
              setState(() => widget.controller.text = v ?? '');
            },
          ),
          if (rule.key == 'rules_template' && current == rotationTemplate)
            const Padding(
              key: Key('convert-rotation-note'),
              padding: EdgeInsets.only(top: 8),
              child: Text(rotationTemplateNote),
            ),
        ],
      );
    }
    return TextField(
      controller: widget.controller,
      keyboardType: TextInputType.number,
      decoration: InputDecoration(
        labelText: rule.label,
        helperText: rule.help,
        errorText: rule.validate(widget.controller.text.trim()),
      ),
      onChanged: (_) {
        widget.onTyped();
        setState(() {});
      },
    );
  }
}
