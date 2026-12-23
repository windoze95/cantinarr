import 'package:dio/dio.dart';

class DestinationChoice {
  final String key;
  final String label;
  final String? path;
  final bool? available;

  DestinationChoice.fromJson(Map<String, dynamic> json)
      : key = json['key'] as String? ?? '',
        label = json['label'] as String,
        path = json['path'] as String?,
        available = json['available'] as bool?;

  String get displayName => path?.isNotEmpty == true ? path! : label;

  static List<DestinationChoice> list(Object? value) =>
      (value as List? ?? const [])
          .cast<Map<String, dynamic>>()
          .map(DestinationChoice.fromJson)
          .toList(growable: false);

  static DestinationChoice? optional(Object? value) => value == null
      ? null
      : DestinationChoice.fromJson(value as Map<String, dynamic>);
}

class DestinationOptions {
  final String instanceId;
  final bool applicable;
  final bool canChoose;
  final String? revision;
  final String? existingTitleRevision;
  final String? defaultKey;
  final String? blocker;
  final List<DestinationChoice> choices;
  final DestinationChoice? original;

  DestinationOptions.fromJson(Map<String, dynamic> json)
      : instanceId = json['destination_instance_id'] as String? ?? '',
        applicable = json['destination_applicable'] == true,
        canChoose = json['can_choose_destination'] == true,
        revision = json['destination_revision'] as String?,
        existingTitleRevision = json['existing_title_revision'] as String?,
        defaultKey = json['default_destination_key'] as String?,
        blocker = json['destination_blocker'] as String?,
        choices = DestinationChoice.list(json['destinations']),
        original = DestinationChoice.optional(json['original_destination']);

  DestinationChoice? get defaultChoice =>
      choices.where((root) => root.key == defaultKey).firstOrNull;
}

/// A revision alone confirms the displayed automatic choice. An explicit
/// choice also has a key. Existing titles carry an identity precondition
/// instead of a folder selection.
class DestinationSelection {
  final String revision;
  final String? key;
  final bool _existingTitle;
  const DestinationSelection(this.revision, {this.key})
      : _existingTitle = false;
  const DestinationSelection.existingTitle(this.revision)
      : _existingTitle = true,
        key = null;

  Map<String, String> toJson() => _existingTitle
      ? {'existing_title_revision': revision}
      : {
          'destination_revision': revision,
          if (key != null) 'destination_key': key!,
        };
}

String? destinationErrorCode(Object error) {
  final data = error is DioException ? error.response?.data : null;
  final code = data is Map ? data['code'] : null;
  return switch (code) {
    'destination_changed' ||
    'destination_unavailable' ||
    'destination_not_applicable' ||
    'destination_choice_forbidden' ||
    'destinations_unreadable' ||
    'invalid_destination' =>
      code as String,
    _ => null,
  };
}
