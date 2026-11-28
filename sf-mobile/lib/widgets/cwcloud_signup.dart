import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:url_launcher/url_launcher.dart';

import '../providers/providers.dart';
import 'ai_connections.dart';

/// The CWCloud console root, for a build that could not read the server's.
///
/// The API serves the deployment's own (SF_CWCLOUD_CONSOLE_URL, as
/// `cwcloudConsoleUrl` in /v1/config), which wins; a fork can also bake its
/// own in with `--dart-define=SF_CWCLOUD_CONSOLE_URL=https://console.example.com`.
const _consoleFallback = String.fromEnvironment(
  'SF_CWCLOUD_CONSOLE_URL',
  defaultValue: 'https://console.cwcloud.tech',
);

/// `<console>/signup`: where "Create a CWCloud account" goes.
String cwcloudSignupUrl(Map<String, dynamic>? config) {
  String usable(Object? value) => (value ?? '').toString().trim();
  var base = usable(config?['cwcloudConsoleUrl']);
  if (base.isEmpty) base = usable(_consoleFallback);
  if (base.isEmpty) base = 'https://console.cwcloud.tech';
  return '${base.replaceAll(RegExp(r'/+$'), '')}/signup';
}

/// Opens the CWCloud signup page outside the app.
Future<void> openCwcloudSignup(WidgetRef ref) async {
  final config = ref.read(serverConfigProvider).valueOrNull;
  await launchUrl(Uri.parse(cwcloudSignupUrl(config)), mode: LaunchMode.externalApplication);
}

/// "Create a CWCloud account", beside the provider picker: CWCloud is the
/// first provider in it, and somebody choosing it without an account needs
/// somewhere to get the key the form then asks for.
class CwcloudSignupButton extends ConsumerWidget {
  const CwcloudSignupButton({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final t = ref.watch(tProvider);
    // Watched so the server's address is there by the time it is tapped.
    ref.watch(serverConfigProvider);
    return OutlinedButton.icon(
      onPressed: () => openCwcloudSignup(ref),
      icon: const Icon(Icons.open_in_new, size: 18),
      label: Text(t('ai.createCwcloudAccount')),
    );
  }
}

/// The member's AI subscriptions on a page of their own, for the assistant's
/// "no subscription" dialog to land on.
class AiSubscriptionsScreen extends ConsumerWidget {
  const AiSubscriptionsScreen({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final t = ref.watch(tProvider);
    return Scaffold(
      appBar: AppBar(title: Text(t('ai.title'))),
      body: ListView(
        padding: const EdgeInsets.all(12),
        children: const [AiConnectionsSection()],
      ),
    );
  }
}

/// "Add an AI subscription first", instead of sending a question that has
/// nothing to go through. Two ways out: the subscriptions screen, for a member
/// who already has a key, and a CWCloud account, for one who has none.
Future<void> showNoAiSubscriptionDialog(BuildContext context, WidgetRef ref) {
  final t = ref.read(tProvider);
  return showDialog<void>(
    context: context,
    builder: (dialog) => AlertDialog(
      title: Text(t('ai.noSubscriptionTitle')),
      content: Text(t('ai.noSubscriptionMessage')),
      actions: [
        TextButton(
          onPressed: () => openCwcloudSignup(ref),
          child: Text(t('ai.createCwcloudAccount')),
        ),
        FilledButton(
          onPressed: () async {
            Navigator.of(dialog).pop();
            await Navigator.of(context).push(
              MaterialPageRoute<void>(builder: (_) => const AiSubscriptionsScreen()),
            );
            // Back from the screen: whatever was added there is what the
            // next question goes through.
            ref.invalidate(aiConnectionsProvider);
          },
          child: Text(t('ai.goToSubscriptions')),
        ),
      ],
    ),
  );
}
