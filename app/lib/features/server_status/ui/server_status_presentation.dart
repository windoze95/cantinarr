import 'package:cantinarr/l10n/l10n.dart';
import 'package:flutter/material.dart';
import 'package:intl/intl.dart';

import '../../../core/theme/app_theme.dart';
import '../data/server_status.dart';

extension ServerHealthPresentation on ServerHealth {
  Color get color => switch (this) {
        ServerHealth.up => AppTheme.success,
        ServerHealth.checking || ServerHealth.maintenance => AppTheme.info,
        ServerHealth.partial => AppTheme.warning,
        ServerHealth.down => AppTheme.danger,
        ServerHealth.unknown => AppTheme.textMuted,
      };

  IconData get icon => switch (this) {
        ServerHealth.up => Icons.check_circle_outline,
        ServerHealth.checking => Icons.hourglass_empty,
        ServerHealth.maintenance => Icons.build_outlined,
        ServerHealth.partial => Icons.warning_amber_rounded,
        ServerHealth.down => Icons.error_outline,
        ServerHealth.unknown => Icons.help_outline,
      };

  /// The line for everything together.
  String headline(BuildContext context) => switch (this) {
        ServerHealth.up ||
        ServerHealth.checking =>
          context.l10n.serverStatusAllUp,
        ServerHealth.maintenance => context.l10n.serverStatusMaintenance,
        ServerHealth.partial => context.l10n.serverStatusPartlyDown,
        ServerHealth.down => context.l10n.serverStatusAllDown,
        ServerHealth.unknown => context.l10n.serverStatusUnknown,
      };

  /// The word next to one service.
  String label(BuildContext context) => switch (this) {
        ServerHealth.up => context.l10n.serverStatusUp,
        ServerHealth.checking => context.l10n.serverStatusChecking,
        ServerHealth.maintenance => context.l10n.serverStatusInMaintenance,
        ServerHealth.partial ||
        ServerHealth.down =>
          context.l10n.serverStatusDown,
        ServerHealth.unknown => context.l10n.serverStatusNoData,
      };
}

Color incidentColor(String style) => switch (style) {
      'danger' => AppTheme.danger,
      'warning' => AppTheme.warning,
      _ => AppTheme.accent,
    };

String? maintenanceEnd(BuildContext context, ServerMaintenance item) {
  final endsAt = item.endsAt;
  if (endsAt == null) return null;
  final locale = context.l10n.dateLocale;
  final now = DateTime.now();
  final today = endsAt.year == now.year &&
      endsAt.month == now.month &&
      endsAt.day == now.day;
  return context.l10n.serverStatusUntil(today
      ? DateFormat.jm(locale).format(endsAt)
      : DateFormat.MMMEd(locale).add_jm().format(endsAt));
}
