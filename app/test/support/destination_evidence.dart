import 'dart:io';
import 'dart:ui' as ui;

import 'package:cantinarr/core/theme/app_theme.dart';
import 'package:flutter/material.dart';
import 'package:flutter/rendering.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

const _directory = String.fromEnvironment('DESTINATION_EVIDENCE_DIR');
const _font = String.fromEnvironment('DESTINATION_EVIDENCE_FONT');
const _family = 'Destination evidence font';
const _boundary = ValueKey('destination-evidence-frame');
bool _loaded = false;
bool get destinationEvidenceEnabled => _directory.isNotEmpty;

Future<void> loadDestinationEvidenceFont(WidgetTester tester) async {
  if (_directory.isEmpty || _loaded) return;
  await tester.runAsync(() async {
    // The opt-in renderer runs without flutter_tester's test-font flag so
    // component styles without an explicit family also use readable fonts.
    final font = ByteData.sublistView(await File(_font).readAsBytes());
    await (FontLoader(_family)..addFont(Future.value(font))).load();
    await (FontLoader('MaterialIcons')
          ..addFont(rootBundle.load('fonts/MaterialIcons-Regular.otf')))
        .load();
  });
  _loaded = true;
}

ThemeData? destinationEvidenceTheme() => _directory.isEmpty
    ? null
    : AppTheme.dark.copyWith(
        textTheme: AppTheme.dark.textTheme.apply(fontFamily: _family),
        primaryTextTheme:
            AppTheme.dark.primaryTextTheme.apply(fontFamily: _family),
      );

Widget destinationEvidenceFrame(Widget child) =>
    _directory.isEmpty ? child : RepaintBoundary(key: _boundary, child: child);

Future<void> captureDestinationEvidence(
    WidgetTester tester, String name) async {
  if (_directory.isEmpty) return;
  final boundary =
      tester.renderObject<RenderRepaintBoundary>(find.byKey(_boundary));
  await tester.runAsync(() async {
    final image = await boundary.toImage(pixelRatio: 2);
    try {
      final png = (await image.toByteData(format: ui.ImageByteFormat.png))!;
      await File('$_directory/$name.png').writeAsBytes(
        png.buffer.asUint8List(png.offsetInBytes, png.lengthInBytes),
      );
    } finally {
      image.dispose();
    }
  });
}
