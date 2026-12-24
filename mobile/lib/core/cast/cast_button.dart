import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import 'cast_models.dart';
import 'cast_service.dart';

/// App-bar Cast button. Hidden when Cast is unavailable; opens a bottom sheet
/// listing discovered devices, or the active session with "Stop casting".
class CastButton extends ConsumerStatefulWidget {
  const CastButton({super.key, this.media});

  /// The item to cast, or null when the current item cannot be cast.
  final CastMediaRequest? media;

  @override
  ConsumerState<CastButton> createState() => _CastButtonState();
}

class _CastButtonState extends ConsumerState<CastButton> {
  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) => _syncMedia());
  }

  @override
  void didUpdateWidget(covariant CastButton oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.media != widget.media) {
      WidgetsBinding.instance.addPostFrameCallback((_) => _syncMedia());
    }
  }

  void _syncMedia() {
    if (!mounted) return;
    ref.read(castControllerProvider.notifier).setMedia(widget.media);
  }

  Future<void> _openSheet() async {
    final controller = ref.read(castControllerProvider.notifier);
    await controller.startDiscovery();
    if (!mounted) return;
    await showModalBottomSheet<void>(
      context: context,
      backgroundColor: const Color(0xFF1C1C1E),
      builder: (_) => const _CastSheet(),
    );
    await controller.stopDiscovery();
  }

  @override
  Widget build(BuildContext context) {
    ref.listen<CastState>(castControllerProvider, (previous, next) {
      final isNewError =
          next.error.isNotEmpty &&
          (previous == null || next.errorSeq != previous.errorSeq);
      if (!isNewError || !context.mounted) return;
      ScaffoldMessenger.of(context)
          .showSnackBar(SnackBar(content: Text(next.error)));
    });

    final state = ref.watch(castControllerProvider);
    if (!state.available) return const SizedBox.shrink();

    final connected = state.session.state == CastConnectionState.connected;
    final connecting = state.session.state == CastConnectionState.connecting;
    final canCast = widget.media != null;
    final canOpen = canCast || connected || connecting;

    return IconButton(
      key: const Key('cast-button'),
      icon: Icon(
        connected || connecting ? Icons.cast_connected : Icons.cast,
        color: connected || connecting ? Colors.lightBlueAccent : null,
      ),
      tooltip: !canOpen
          ? 'Casting is not supported for this media'
          : connected
          ? 'Casting to ${state.session.deviceName}'
          : 'Cast',
      onPressed: canOpen ? _openSheet : null,
    );
  }
}

class _CastSheet extends ConsumerWidget {
  const _CastSheet();

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final state = ref.watch(castControllerProvider);
    final controller = ref.read(castControllerProvider.notifier);
    final connected = state.session.state == CastConnectionState.connected;
    final connecting = state.session.state == CastConnectionState.connecting;

    return SafeArea(
      child: Padding(
        padding: const EdgeInsets.symmetric(vertical: 12),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Padding(
              padding: const EdgeInsets.fromLTRB(20, 4, 20, 12),
              child: Text(
                'Cast to device',
                style: Theme.of(context).textTheme.titleMedium?.copyWith(
                  color: Colors.white,
                  fontWeight: FontWeight.w600,
                ),
              ),
            ),
            if (connected || connecting) ...[
              ListTile(
                key: const Key('cast-connected-device'),
                leading: const Icon(
                  Icons.cast_connected,
                  color: Colors.lightBlueAccent,
                ),
                title: Text(
                  state.session.deviceName.isEmpty
                      ? 'Cast device'
                      : state.session.deviceName,
                  style: const TextStyle(color: Colors.white),
                ),
                subtitle: Text(
                  connecting ? 'Connecting…' : 'Connected',
                  style: const TextStyle(color: Colors.white70),
                ),
              ),
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 8, 16, 8),
                child: OutlinedButton.icon(
                  key: const Key('cast-stop-button'),
                  icon: const Icon(Icons.stop_circle_outlined),
                  label: const Text('Stop casting'),
                  onPressed: () async {
                    await controller.disconnect();
                    if (context.mounted) Navigator.of(context).pop();
                  },
                ),
              ),
            ] else if (state.devices.isEmpty)
              const Padding(
                padding: EdgeInsets.symmetric(horizontal: 20, vertical: 20),
                child: Row(
                  children: [
                    SizedBox(
                      width: 20,
                      height: 20,
                      child: CircularProgressIndicator(strokeWidth: 2),
                    ),
                    SizedBox(width: 14),
                    Text(
                      'Looking for devices…',
                      style: TextStyle(color: Colors.white70),
                    ),
                  ],
                ),
              )
            else
              for (final device in state.devices)
                ListTile(
                  key: Key('cast-device-${device.id}'),
                  leading: const Icon(Icons.tv, color: Colors.white70),
                  title: Text(
                    device.name,
                    style: const TextStyle(color: Colors.white),
                  ),
                  onTap: () async {
                    await controller.selectDevice(device);
                    if (context.mounted) Navigator.of(context).pop();
                  },
                ),
          ],
        ),
      ),
    );
  }
}
