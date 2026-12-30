import 'package:cantinarr/l10n/l10n.dart';
import 'package:flutter/material.dart';

import '../layout/adaptive.dart';
import '../theme/app_theme.dart';

/// Room above a page for a [NoticeBar] that comes and goes. Takes no space
/// while [child] is null.
class NoticeSlot extends StatelessWidget {
  final Widget? child;
  const NoticeSlot({required this.child, super.key});

  @override
  Widget build(BuildContext context) => AnimatedSize(
        duration: MediaQuery.disableAnimationsOf(context)
            ? Duration.zero
            : AppTheme.motionMedium,
        curve: Curves.easeOutCubic,
        alignment: Alignment.topCenter,
        child: child ?? const SizedBox(width: double.infinity),
      );
}

/// One slim line with something worth knowing, and a tap away the rest.
class NoticeBar extends StatelessWidget {
  final IconData icon;
  final Color color;
  final String title;
  final String detail;
  final int more;

  /// Null for a notice that stays until what it says is over.
  final VoidCallback? onDismiss;
  final VoidCallback onTap;

  const NoticeBar({
    required this.icon,
    required this.color,
    required this.title,
    required this.detail,
    this.more = 0,
    required this.onTap,
    this.onDismiss,
    super.key,
  });

  @override
  Widget build(BuildContext context) {
    final line = [
      if (detail.isNotEmpty) detail.replaceAll(RegExp(r'\s+'), ' '),
      if (more > 0) context.l10n.noticeMore(more),
    ].join(' · ');
    // In line with the rows below it.
    final side = AppBreakpoints.isDesktop(context) ? 24.0 : 16.0;
    return Padding(
      padding: EdgeInsets.fromLTRB(side, 8, side, 4),
      child: Material(
        color: Color.alphaBlend(
            color.withValues(alpha: 0.1), AppTheme.surfaceVariant),
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(AppTheme.radiusMedium),
          side: BorderSide(color: color.withValues(alpha: 0.3)),
        ),
        clipBehavior: Clip.antiAlias,
        child: InkWell(
          onTap: onTap,
          child: Padding(
            padding: const EdgeInsets.fromLTRB(14, 6, 4, 6),
            child: ConstrainedBox(
              constraints: const BoxConstraints(minHeight: 40),
              child: Row(
                children: [
                  Icon(icon, size: 20, color: color),
                  const SizedBox(width: 12),
                  Expanded(
                    child: Column(
                      mainAxisSize: MainAxisSize.min,
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Text(
                          title,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: const TextStyle(
                            color: AppTheme.textPrimary,
                            fontWeight: FontWeight.w600,
                            fontSize: 14,
                          ),
                        ),
                        if (line.isNotEmpty)
                          Text(
                            line,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: const TextStyle(
                              color: AppTheme.textSecondary,
                              fontSize: 12.5,
                            ),
                          ),
                      ],
                    ),
                  ),
                  if (onDismiss != null)
                    IconButton(
                      onPressed: onDismiss,
                      tooltip: context.l10n.appDismiss,
                      icon: const Icon(Icons.close, size: 18),
                      color: AppTheme.textSecondary,
                    )
                  else
                    const Padding(
                      padding: EdgeInsets.symmetric(horizontal: 12),
                      child: Icon(Icons.chevron_right,
                          size: 20, color: AppTheme.textMuted),
                    ),
                ],
              ),
            ),
          ),
        ),
      ),
    );
  }
}
