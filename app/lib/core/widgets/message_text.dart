import 'package:flutter/gestures.dart';
import 'package:flutter/material.dart';
import 'package:url_launcher/url_launcher.dart';

import '../theme/app_theme.dart';

// A bare address ends before the punctuation of the sentence around it.
final _link = RegExp(r'\[([^\]]+)\]\((https?://[^\s)]+)\)'
    r'|(https?://[^\s)>]*[^\s)>.,;:!?])');

/// Text an administrator wrote, on one line of a notice: links as their label
/// and Markdown marks removed, so nobody reads asterisks.
String plainMessage(String markdown) => _withoutMarks(markdown)
    .replaceAllMapped(_link, (m) => m.group(1) ?? m.group(3)!)
    .trim();

String _withoutMarks(String markdown) => markdown
    .replaceAll('\r\n', '\n')
    .replaceAll(RegExp(r'^\s{0,3}(#{1,6}|>)\s+', multiLine: true), '')
    .replaceAll(RegExp(r'^(\s*)[-*+]\s+', multiLine: true), '• ')
    .replaceAllMapped(
        RegExp(r'(\*\*|__|~~|`)(?=\S)(.+?)(?<=\S)\1'), (m) => m.group(2)!)
    .replaceAllMapped(RegExp(r'(?<![\w*])\*(?=\S)([^*\n]+?)(?<=\S)\*(?![\w*])'),
        (m) => m.group(1)!)
    .replaceAll(RegExp(r'\n{3,}'), '\n\n');

/// Text an administrator wrote, with its links tappable and other Markdown
/// marks removed.
class MessageText extends StatefulWidget {
  final String markdown;
  const MessageText(this.markdown, {super.key});

  @override
  State<MessageText> createState() => _MessageTextState();
}

class _MessageTextState extends State<MessageText> {
  final _recognizers = <TapGestureRecognizer>[];

  void _clear() {
    for (final recognizer in _recognizers) {
      recognizer.dispose();
    }
    _recognizers.clear();
  }

  @override
  void dispose() {
    _clear();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    _clear();
    final text = _withoutMarks(widget.markdown).trim();
    final spans = <InlineSpan>[];
    var end = 0;
    for (final match in _link.allMatches(text)) {
      if (match.start > end) {
        spans.add(TextSpan(text: text.substring(end, match.start)));
      }
      end = match.end;
      final uri = Uri.tryParse(match.group(2) ?? match.group(3)!);
      final recognizer = TapGestureRecognizer()
        ..onTap = uri == null
            ? null
            : () => launchUrl(uri, mode: LaunchMode.externalApplication);
      _recognizers.add(recognizer);
      spans.add(TextSpan(
        text: match.group(1) ?? match.group(3),
        recognizer: recognizer,
        style: const TextStyle(
          color: AppTheme.accent,
          decoration: TextDecoration.underline,
          decorationColor: AppTheme.accent,
        ),
      ));
    }
    if (end < text.length) spans.add(TextSpan(text: text.substring(end)));
    return Text.rich(
      TextSpan(children: spans),
      style: const TextStyle(color: AppTheme.textSecondary, height: 1.4),
    );
  }
}
