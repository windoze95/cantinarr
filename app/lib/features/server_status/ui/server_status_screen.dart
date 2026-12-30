import 'dart:async';

import 'package:cantinarr/l10n/l10n.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:intl/intl.dart';

import '../../../core/layout/adaptive.dart';
import '../../../core/theme/app_theme.dart';
import '../../../core/widgets/app_panel.dart';
import '../../../core/widgets/error_banner.dart';
import '../../../core/widgets/message_text.dart';
import '../data/server_status.dart';
import '../logic/server_status_provider.dart';
import 'server_status_presentation.dart';

/// Everything the connected status page says, for every account: whether it
/// works, what the owner posted about it, and each service by name.
class ServerStatusScreen extends ConsumerStatefulWidget {
  const ServerStatusScreen({super.key});

  @override
  ConsumerState<ServerStatusScreen> createState() => _ServerStatusScreenState();
}

class _ServerStatusScreenState extends ConsumerState<ServerStatusScreen> {
  bool _failed = false;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) => _refresh());
  }

  Future<void> _refresh() async {
    if (!mounted || !ref.read(serverStatusAvailableProvider)) return;
    final read = await ref.read(serverStatusProvider.notifier).refresh();
    if (mounted) setState(() => _failed = !read);
  }

  @override
  Widget build(BuildContext context) {
    final available = ref.watch(serverStatusAvailableProvider);
    final status = ref.watch(serverStatusProvider);
    return Scaffold(
      appBar: AppBar(title: Text(context.l10n.serverStatusTitle)),
      body: CenteredContent(
        child: !available
            ? Center(
                child: Padding(
                  padding: const EdgeInsets.all(24),
                  child: Text(context.l10n.serverStatusNotConnected,
                      textAlign: TextAlign.center),
                ),
              )
            : status == null && !_failed
                ? const Center(
                    child: CircularProgressIndicator(color: AppTheme.accent))
                : RefreshIndicator(
                    onRefresh: _refresh,
                    child: ListView(
                      physics: const AlwaysScrollableScrollPhysics(),
                      padding: const EdgeInsets.fromLTRB(16, 16, 16, 32),
                      children: [
                        if (_failed) ...[
                          ErrorBanner(
                            message: context.l10n.serverStatusCouldNotRefresh,
                            onRetry: () => unawaited(_refresh()),
                          ),
                          const SizedBox(height: 16),
                        ],
                        if (status != null) ..._sections(context, status),
                      ],
                    ),
                  ),
      ),
    );
  }

  List<Widget> _sections(BuildContext context, ServerStatus status) {
    final health = status.health;
    final locale = context.l10n.dateLocale;
    return [
      AppPanel(
        accentColor: health.color,
        child: Row(
          children: [
            Icon(health.icon, size: 32, color: health.color),
            const SizedBox(width: 16),
            Expanded(
              child: Text(health.headline(context),
                  style: Theme.of(context).textTheme.titleLarge),
            ),
          ],
        ),
      ),
      if (status.maintenance.isNotEmpty) ...[
        _Heading(context.l10n.serverStatusMaintenanceHeading),
        for (final item in status.maintenance)
          _Message(
            color: ServerHealth.maintenance.color,
            title: item.title,
            body: item.description,
            footer: maintenanceEnd(context, item),
          ),
      ],
      if (status.incidents.isNotEmpty) ...[
        _Heading(context.l10n.serverStatusMessages),
        for (final item in status.incidents)
          _Message(
            color: incidentColor(item.style),
            title: item.title,
            body: item.content,
            footer: item.createdAt == null
                ? null
                : DateFormat.MMMEd(locale).add_jm().format(item.createdAt!),
          ),
      ],
      if (status.services.isNotEmpty) ...[
        _Heading(context.l10n.serverStatusServices),
        AppPanel(
          padding: EdgeInsets.zero,
          child: Column(
            children: [
              for (final (index, service) in status.services.indexed) ...[
                if (index > 0) const Divider(height: 1, color: AppTheme.border),
                Padding(
                  padding:
                      const EdgeInsets.symmetric(horizontal: 16, vertical: 14),
                  child: MergeSemantics(
                    child: Row(
                      children: [
                        _Dot(service.health.color),
                        const SizedBox(width: 12),
                        Expanded(
                          child: Text(service.name,
                              style: const TextStyle(
                                  fontWeight: FontWeight.w600,
                                  color: AppTheme.textPrimary)),
                        ),
                        const SizedBox(width: 12),
                        Text(
                          service.health.label(context),
                          style: TextStyle(color: service.health.color),
                        ),
                      ],
                    ),
                  ),
                ),
              ],
            ],
          ),
        ),
      ],
    ];
  }
}

class _Heading extends StatelessWidget {
  final String text;
  const _Heading(this.text);

  @override
  Widget build(BuildContext context) => Padding(
        padding: const EdgeInsets.fromLTRB(4, 24, 4, 10),
        child: Semantics(
          header: true,
          child: Text(text, style: Theme.of(context).textTheme.titleMedium),
        ),
      );
}

class _Message extends StatelessWidget {
  final Color color;
  final String title;
  final String body;
  final String? footer;

  const _Message({
    required this.color,
    required this.title,
    required this.body,
    this.footer,
  });

  @override
  Widget build(BuildContext context) => Container(
        margin: const EdgeInsets.only(bottom: 10),
        clipBehavior: Clip.antiAlias,
        decoration: BoxDecoration(
          color: AppTheme.surfaceVariant,
          borderRadius: BorderRadius.circular(AppTheme.radiusLarge),
          border: Border.all(color: AppTheme.border),
        ),
        child: Container(
          width: double.infinity,
          padding: const EdgeInsets.fromLTRB(16, 14, 16, 14),
          decoration: BoxDecoration(
            border:
                BorderDirectional(start: BorderSide(color: color, width: 3)),
          ),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(title,
                  style: const TextStyle(
                      color: AppTheme.textPrimary,
                      fontWeight: FontWeight.w700,
                      fontSize: 15)),
              if (body.trim().isNotEmpty) ...[
                const SizedBox(height: 6),
                MessageText(body),
              ],
              if (footer != null) ...[
                const SizedBox(height: 8),
                Text(footer!,
                    style: const TextStyle(
                        color: AppTheme.textMuted, fontSize: 12)),
              ],
            ],
          ),
        ),
      );
}

class _Dot extends StatelessWidget {
  final Color color;
  const _Dot(this.color);

  @override
  Widget build(BuildContext context) => Container(
        width: 10,
        height: 10,
        decoration: BoxDecoration(color: color, shape: BoxShape.circle),
      );
}
