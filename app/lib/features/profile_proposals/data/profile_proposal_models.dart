/// A server-authored preview and its decision status. Execution material
/// remains on the server.
class ProfileChangeProposal {
  final int id;
  final String status;
  final String service;
  final String instanceId;
  final String instanceName;
  final int profileId;
  final String profileName;
  final String actionKind;
  final int? settingChangeId;
  final String proposedByName;
  final String sourceClient;
  final List<String> diff;
  final DateTime? createdAt;
  final DateTime? expiresAt;
  final String decidedByName;
  final String rejectNote;
  final String resultText;

  /// Detail-only live check for a pending proposal: 'applicable', 'stale',
  /// or 'unavailable'. Empty when the server didn't compute it.
  final String currentStatus;

  const ProfileChangeProposal({
    required this.id,
    required this.status,
    required this.service,
    required this.instanceId,
    required this.instanceName,
    required this.profileId,
    required this.profileName,
    required this.proposedByName,
    this.actionKind = '',
    this.settingChangeId,
    this.sourceClient = '',
    this.diff = const [],
    this.createdAt,
    this.expiresAt,
    this.decidedByName = '',
    this.rejectNote = '',
    this.resultText = '',
    this.currentStatus = '',
  });

  bool get isPending => status == 'pending';
  bool get submitsCommand =>
      actionKind.isNotEmpty && actionKind != 'upsert_custom_format';
  bool get supported => const {
        '',
        'upsert_custom_format',
        'trigger_search',
        'grab_release',
        'remove_queue_item',
        'remediate_queue_item',
        'execute_manual_import',
        'rescan_media',
      }.contains(actionKind);

  factory ProfileChangeProposal.fromJson(Map<String, dynamic> json) =>
      ProfileChangeProposal(
        id: (json['id'] as num?)?.toInt() ?? 0,
        status: json['status'] as String? ?? '',
        service: json['service'] as String? ?? '',
        instanceId: json['instance_id'] as String? ?? '',
        instanceName: json['instance_name'] as String? ?? '',
        profileId: (json['profile_id'] as num?)?.toInt() ?? 0,
        profileName: json['profile_name'] as String? ?? '',
        actionKind: json['action_kind'] as String? ?? '',
        settingChangeId: (json['setting_change_id'] as num?)?.toInt(),
        proposedByName: json['proposed_by_name'] as String? ?? '',
        sourceClient: json['source_client'] as String? ?? '',
        diff: ((json['diff'] as List?) ?? const [])
            .map((line) => line.toString())
            .toList(growable: false),
        createdAt: DateTime.tryParse(json['created_at'] as String? ?? ''),
        expiresAt: DateTime.tryParse(json['expires_at'] as String? ?? ''),
        decidedByName: json['decided_by_name'] as String? ?? '',
        rejectNote: json['reject_note'] as String? ?? '',
        resultText: json['result_text'] as String? ?? '',
        currentStatus: json['current_status'] as String? ?? '',
      );

  /// Human label for a decided proposal's lifecycle state.
  String get statusLabel {
    switch (status) {
      case 'pending':
        return 'Awaiting approval';
      case 'executing':
        return 'Applying…';
      case 'applied':
        return 'Applied';
      case 'rejected':
        return 'Rejected';
      case 'superseded':
        return 'Replaced by a newer proposal';
      case 'expired':
        return 'Expired';
      case 'failed':
        return 'Not applied';
      case 'outcome_unknown':
        return 'Outcome unknown';
      default:
        return status;
    }
  }
}
