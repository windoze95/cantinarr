import 'package:cantinarr/core/widgets/settings_save_action.dart';
import 'package:flutter/material.dart';
import 'package:flutter/semantics.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  testWidgets('validation fits in the remaining editor space with Save',
      (tester) async {
    await tester.pumpWidget(MaterialApp(
        home: Material(
      child: Center(
          child: SizedBox(
        width: 320,
        height: 115,
        child: SettingsSaveAction(
          hasChanges: () => true,
          feedback: Text(List.filled(24, 'Check this setting.').join(' ')),
          button: (focus) => FilledButton(
              focusNode: focus, onPressed: () {}, child: const Text('Save')),
          content: (save) =>
              ListView(children: [const SizedBox(height: 600), save]),
        ),
      )),
    )));
    await tester.pumpAndSettle();
    expect(find.text('Save').hitTestable(), findsOneWidget);
    expect(
        find
            .textContaining('Check this setting.')
            .hitTestable(at: Alignment.topCenter),
        findsOneWidget);
    expect(tester.takeException(), isNull);
  });

  testWidgets('one Save across both clipping edges, unmounted slots and resize',
      (tester) async {
    final scroll = ScrollController();
    final dirty = ValueNotifier(false);
    addTearDown(scroll.dispose);
    addTearDown(dirty.dispose);
    final save = find.widgetWithText(FilledButton, 'Save these settings');
    var writes = 0;
    tester.view.devicePixelRatio = 1;
    tester.view.physicalSize = const Size(360, 640);
    tester.view.padding = const FakeViewPadding(bottom: 24);
    addTearDown(tester.view.reset);

    await tester.pumpWidget(MaterialApp(
        home: Scaffold(
      appBar: AppBar(title: const Text('Editor')),
      body: Center(
          child: ConstrainedBox(
        constraints: const BoxConstraints(maxWidth: 720),
        child: MediaQuery(
          data: MediaQueryData.fromView(tester.view)
              .copyWith(textScaler: const TextScaler.linear(2)),
          child: SettingsSaveAction(
            edits: dirty,
            hasChanges: () => dirty.value,
            button: (focus) => FilledButton(
                focusNode: focus,
                onPressed: () => writes++,
                child: const Text('Save these settings')),
            content: (inline) => ListView(
              controller: scroll,
              children: [
                const SizedBox(height: 1400),
                inline,
                const SizedBox(height: 1400)
              ],
            ),
          ),
        ),
      )),
    )));
    await tester.pumpAndSettle();
    expect(save, findsNothing);
    dirty.value = true;
    await tester.pumpAndSettle();
    FocusNode active() {
      expect(save.hitTestable(), findsOneWidget);
      expect(find.bySemanticsLabel('Save these settings'), findsOneWidget);
      expect(
          tester
              .getSemantics(save)
              .getSemanticsData()
              .hasAction(SemanticsAction.tap),
          isTrue);
      return tester.widget<FilledButton>(save).focusNode!;
    }

    final footer = active();
    expect(tester.getRect(save).bottom, lessThanOrEqualTo(616));
    expect(scroll.offset, 0);
    footer.requestFocus();
    await tester.pumpAndSettle();
    final top = tester.getTopLeft(find.byType(ListView)).dy;
    final buttonHeight = tester.getSize(save).height;
    // Its centre is in bounds, but one pixel of the inline hit target isn't.
    final justClipped = 1400 + buttonHeight - (616 - top) - 1;
    scroll.jumpTo(justClipped);
    await tester.pumpAndSettle();
    expect(active(), same(footer));
    scroll.jumpTo(justClipped + 2);
    await tester.pumpAndSettle();
    final inline = active();
    expect(inline, isNot(same(footer)));
    expect(inline.hasFocus, isTrue);
    expect(scroll.offset, justClipped + 2);
    scroll.jumpTo(1401);
    await tester.pumpAndSettle();
    expect(active(), same(footer));
    expect(footer.hasFocus, isTrue);
    scroll.jumpTo(1400);
    await tester.pumpAndSettle();
    expect(active(), same(inline));
    await tester.sendKeyEvent(LogicalKeyboardKey.enter);
    expect(writes, 1);
    scroll.jumpTo(scroll.position.maxScrollExtent);
    await tester.pumpAndSettle();
    expect(active(), same(footer));
    tester.view.physicalSize = const Size(1280, 800);
    await tester.pumpAndSettle();
    expect(active(), same(footer));
    expect(tester.getRect(save).width, lessThanOrEqualTo(720));
    dirty.value = false;
    await tester.pumpAndSettle();
    expect(save.hitTestable(), findsNothing);
  });
}
