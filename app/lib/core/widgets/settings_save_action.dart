import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';

import '../theme/app_theme.dart';

/// The full-width Save button shared by Discover, request settings and AI limits.
class SettingsSaveButton extends StatelessWidget {
  const SettingsSaveButton({
    super.key,
    required this.focusNode,
    required this.label,
    required this.saving,
    required this.onPressed,
  });

  final FocusNode focusNode;
  final String label;
  final bool saving;
  final VoidCallback? onPressed;

  @override
  Widget build(BuildContext context) => ElevatedButton(
        focusNode: focusNode,
        style: ElevatedButton.styleFrom(
          backgroundColor: AppTheme.accent,
          foregroundColor: AppTheme.onAccent,
          padding: const EdgeInsets.symmetric(vertical: 14),
        ),
        onPressed: saving ? null : onPressed,
        child: saving
            ? const SizedBox.square(
                dimension: 20,
                child: CircularProgressIndicator(
                    strokeWidth: 2, color: AppTheme.onAccent))
            : Text(label),
      );
}

/// Keeps an editor's own submit action reachable without moving its fields.
/// [content] places the supplied inline button at its normal position, which
/// need not be the last (or even a currently mounted) child of the list.
class SettingsSaveAction extends StatefulWidget {
  const SettingsSaveAction({
    super.key,
    required this.hasChanges,
    this.edits,
    required this.button,
    required this.content,
    this.feedback,
    this.shrinkWrap = false,
  });

  final bool Function() hasChanges;
  final Listenable? edits;
  final Widget Function(FocusNode) button;
  final Widget Function(Widget inline) content;

  /// Validation or error feedback that belongs beside the active button.
  final Widget? feedback;
  final bool shrinkWrap;

  @override
  State<SettingsSaveAction> createState() => _SettingsSaveActionState();
}

class _SettingsSaveActionState extends State<SettingsSaveAction> {
  final _viewport = GlobalKey();
  final _slot = GlobalKey();
  final _footer = GlobalKey();
  final _inlineFocus = FocusNode();
  final _footerFocus = FocusNode();
  bool _sticky = false;
  bool _scheduled = false;
  _SettingsSaveFeedbackState? _feedbackHost;
  bool _current = true;

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _feedbackHost =
        context.findAncestorStateOfType<_SettingsSaveFeedbackState>();
    _current = ModalRoute.isCurrentOf(context) ?? true;
  }

  @override
  void initState() {
    super.initState();
    widget.edits?.addListener(_scheduleMeasurement);
  }

  @override
  void didUpdateWidget(SettingsSaveAction oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.edits != widget.edits) {
      oldWidget.edits?.removeListener(_scheduleMeasurement);
      widget.edits?.addListener(_scheduleMeasurement);
    }
  }

  @override
  void dispose() {
    final host = _feedbackHost;
    WidgetsBinding.instance
        .addPostFrameCallback((_) => host?.setHeight(this, 0));
    widget.edits?.removeListener(_scheduleMeasurement);
    _inlineFocus.dispose();
    _footerFocus.dispose();
    super.dispose();
  }

  void _scheduleMeasurement() {
    if (_scheduled) return;
    _scheduled = true;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      _scheduled = false;
      if (!mounted) return;
      final footer = _footer.currentContext?.findRenderObject() as RenderBox?;
      _feedbackHost?.setHeight(this, _current ? footer?.size.height ?? 0 : 0);
      final dirty = widget.hasChanges();
      if (!dirty && !_sticky) return;
      final inlineFits = _inlineFits();
      final sticky = dirty && !inlineFits;
      if (sticky == _sticky) return;
      final transferFocus = (sticky || inlineFits) &&
          (_sticky ? _footerFocus : _inlineFocus).hasFocus;
      setState(() => _sticky = sticky);
      if (transferFocus) {
        WidgetsBinding.instance.addPostFrameCallback((_) {
          if (!mounted) return;
          final target = _sticky ? _footerFocus : _inlineFocus;
          if (target.context != null && target.canRequestFocus) {
            target.requestFocus();
          }
        });
      }
    });
    WidgetsBinding.instance.ensureVisualUpdate();
  }

  bool _inlineFits() {
    final slot = _slot.currentContext?.findRenderObject() as RenderBox?;
    final viewport = _viewport.currentContext?.findRenderObject() as RenderBox?;
    if (slot == null ||
        viewport == null ||
        !slot.hasSize ||
        !viewport.hasSize) {
      return false;
    }
    // Compare at the current scroll offset, in the viewport that will be
    // available when the footer releases its row. Measuring against the
    // screen would count the app bars, keyboard, and shell chrome as usable.
    final topLeft = slot.localToGlobal(Offset.zero, ancestor: viewport);
    final rect = topLeft & slot.size;
    return rect.left >= -precisionErrorTolerance &&
        rect.top >= -precisionErrorTolerance &&
        rect.right <= viewport.size.width + precisionErrorTolerance &&
        rect.bottom <= viewport.size.height + precisionErrorTolerance;
  }

  bool _layoutChanged(Notification notification) {
    _scheduleMeasurement();
    return false;
  }

  @override
  Widget build(BuildContext context) {
    _scheduleMeasurement();
    // An IndexedStack with no selected child still lays out the button, but
    // excludes it from painting, hit testing, focus traversal, and semantics.
    final button = KeyedSubtree(key: _slot, child: widget.button(_inlineFocus));
    final feedback = widget.feedback;
    final inline = IndexedStack(
      index: _sticky ? null : 0,
      sizing: StackFit.passthrough,
      children: [
        if (feedback == null)
          button
        else
          Column(mainAxisSize: MainAxisSize.min, children: [feedback, button]),
      ],
    );
    return SafeArea(
      top: false,
      child: LayoutBuilder(
          builder: (context, bounds) => Column(
                key: _viewport,
                mainAxisSize:
                    widget.shrinkWrap ? MainAxisSize.min : MainAxisSize.max,
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  Flexible(
                    fit: widget.shrinkWrap ? FlexFit.loose : FlexFit.tight,
                    child: NotificationListener<ScrollMetricsNotification>(
                      onNotification: _layoutChanged,
                      child: NotificationListener<ScrollNotification>(
                        onNotification: _layoutChanged,
                        child: widget.content(inline),
                      ),
                    ),
                  ),
                  if (_sticky)
                    ConstrainedBox(
                        constraints:
                            BoxConstraints(maxHeight: bounds.maxHeight),
                        child: Material(
                          key: _footer,
                          color: Theme.of(context).colorScheme.surface,
                          child: Padding(
                            padding: const EdgeInsets.symmetric(
                                horizontal: 16, vertical: 8),
                            child: Column(
                              mainAxisSize: MainAxisSize.min,
                              crossAxisAlignment: CrossAxisAlignment.stretch,
                              children: [
                                if (feedback != null)
                                  Flexible(
                                      child: ConstrainedBox(
                                    constraints: BoxConstraints(
                                        maxHeight: bounds.maxHeight * .25),
                                    child:
                                        SingleChildScrollView(child: feedback),
                                  )),
                                widget.button(_footerFocus),
                              ],
                            ),
                          ),
                        )),
                ],
              )),
    );
  }
}

/// The shell Scaffold presents floating snack bars for its routed editors.
/// Leave their retry action uncovered, including while the IME is open.
class SettingsSaveFeedback extends StatefulWidget {
  const SettingsSaveFeedback({super.key, required this.child});
  final Widget child;

  @override
  State<SettingsSaveFeedback> createState() => _SettingsSaveFeedbackState();
}

class _SettingsSaveFeedbackState extends State<SettingsSaveFeedback> {
  Object? _owner;
  double _height = 0;

  void setHeight(Object owner, double height) {
    if (!mounted || (height == 0 && owner != _owner)) return;
    _owner = height == 0 ? null : owner;
    if (height != _height) setState(() => _height = height);
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final snack = theme.snackBarTheme;
    final margin =
        snack.insetPadding ?? const EdgeInsets.fromLTRB(15, 5, 15, 10);
    return Theme(
      data: _height == 0
          ? theme
          : theme.copyWith(
              snackBarTheme: snack.copyWith(
              insetPadding: margin + EdgeInsets.only(bottom: _height),
            )),
      child: widget.child,
    );
  }
}
