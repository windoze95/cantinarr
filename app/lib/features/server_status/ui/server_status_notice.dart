import 'package:cantinarr/l10n/l10n.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';

import '../../../core/widgets/message_text.dart';
import '../../../core/widgets/notice_bar.dart';
import '../data/server_status.dart';
import '../logic/server_status_provider.dart';
import 'server_status_presentation.dart';

/// One slim line above Discover, only when there is something to know: an
/// outage first, then maintenance, then an incident the owner posted. The rest
/// is a tap away on the status screen.
class ServerStatusNotice extends ConsumerWidget {
  const ServerStatusNotice({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final status = ref.watch(serverStatusProvider);
    final open = ref.watch(openIncidentsProvider);
    final down = status?.downServices ?? const <ServerStatusService>[];
    final maintenance = status?.maintenance ?? const <ServerMaintenance>[];
    final waiting = (down.isEmpty ? 0 : 1) + maintenance.length + open.length;

    void openStatus() => context.push('/status');
    Widget? bar;
    if (down.isNotEmpty) {
      final health = status!.health;
      bar = NoticeBar(
        icon: health.icon,
        color: ServerHealth.down.color,
        title: down.length == 1
            ? context.l10n.serverStatusServiceDown(down.single.name)
            : health.headline(context),
        detail: down.length == 1
            ? ''
            : down.map((service) => service.name).join(', '),
        more: waiting - 1,
        onTap: openStatus,
      );
    } else if (maintenance.isNotEmpty) {
      final item = maintenance.first;
      bar = NoticeBar(
        icon: ServerHealth.maintenance.icon,
        color: ServerHealth.maintenance.color,
        title: item.title,
        detail: maintenanceEnd(context, item) ?? plainMessage(item.description),
        more: waiting - 1,
        onTap: openStatus,
      );
    } else if (open.isNotEmpty) {
      final item = open.first;
      bar = NoticeBar(
        icon: Icons.info_outline,
        color: incidentColor(item.style),
        title: item.title,
        detail: plainMessage(item.content),
        more: waiting - 1,
        onTap: openStatus,
        onDismiss: () => dismissIncident(ref, item),
      );
    }
    return NoticeSlot(child: bar);
  }
}
