import 'dart:typed_data';
import 'package:flutter/material.dart';
import 'package:video_player/video_player.dart';
import '../../../models/immich_asset.dart';
import '../../../core/format.dart';

/// Pure presentation card for a single asset.
/// Loads bytes via Image.memory (never Image.network) — caller supplies bytes.
class SwipeCard extends StatelessWidget {
  const SwipeCard({
    super.key,
    required this.asset,
    this.imageBytes,
    this.videoController,
    this.videoLoading = false,
    this.onFavoriteToggle,
    this.onSave,
    this.saveBusy = false,
    this.onInfo,
  });
  final ImmichAsset asset;
  final Uint8List? imageBytes;
  final VideoPlayerController? videoController;
  /// True while the player for this video is being initialised after a tap.
  final bool videoLoading;
  final VoidCallback? onFavoriteToggle;
  /// Saves the shown picture to the device. Only pictures get a save button;
  /// videos never show one, even when this callback is supplied.
  final VoidCallback? onSave;
  /// True while a save for this picture is in flight (disables the button).
  final bool saveBusy;
  final VoidCallback? onInfo;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;

    Widget media;
    if (asset.isVideo && videoController != null && videoController!.value.isInitialized) {
      media = ClipRRect(
        borderRadius: BorderRadius.circular(24),
        child: Stack(fit: StackFit.expand, children: [
          FittedBox(
            fit: BoxFit.cover,
            child: SizedBox(
              width: videoController!.value.size.width,
              height: videoController!.value.size.height,
              child: VideoPlayer(videoController!),
            ),
          ),
          // subtle play affordance when paused
          if (!videoController!.value.isPlaying && !videoLoading) _playOverlay(),
        ]),
      );
    } else if (imageBytes != null) {
      media = ClipRRect(
        borderRadius: BorderRadius.circular(24),
        child: Image.memory(imageBytes!, fit: BoxFit.cover, width: double.infinity, height: double.infinity),
      );
    } else {
      // shimmer-like placeholder
      media = ClipRRect(
        borderRadius: BorderRadius.circular(24),
        child: Container(
          color: isDark ? const Color(0xFF1E1E32) : const Color(0xFFE8E8F0),
          child: Center(
            child: Column(mainAxisSize: MainAxisSize.min, children: [
              SizedBox(
                width: 28,
                height: 28,
                child: CircularProgressIndicator(strokeWidth: 2.5, color: scheme.primary),
              ),
              const SizedBox(height: 12),
              Text('Loading…',
                  style: Theme.of(context).textTheme.labelMedium?.copyWith(
                        color: scheme.onSurfaceVariant,
                        fontWeight: FontWeight.w600,
                      )),
            ]),
          ),
        ),
      );
    }

    final dateLabel = _formatDate(asset.fileCreatedAt);

    return Container(
      decoration: BoxDecoration(
        borderRadius: BorderRadius.circular(24),
        boxShadow: [
          BoxShadow(
            color: Colors.black.withValues(alpha: isDark ? 0.45 : 0.18),
            blurRadius: 24,
            offset: const Offset(0, 12),
          ),
        ],
      ),
      child: Card(
        margin: EdgeInsets.zero,
        clipBehavior: Clip.antiAlias,
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(24)),
        child: Stack(fit: StackFit.expand, children: [
          media,

          // Video with no player yet: the user taps to fetch the original and
          // start playback, so nothing is downloaded before that tap.
          if (asset.isVideo && !(videoController?.value.isInitialized ?? false) && !videoLoading) _playOverlay(),

          // ...and a spinner while that fetch/initialise is in flight.
          if (asset.isVideo && videoLoading)
            Center(
              child: Container(
                width: 56,
                height: 56,
                alignment: Alignment.center,
                decoration: BoxDecoration(
                  color: Colors.black.withValues(alpha: 0.45),
                  shape: BoxShape.circle,
                  border: Border.all(color: Colors.white.withValues(alpha: 0.8), width: 1.5),
                ),
                child: const SizedBox(
                  width: 26,
                  height: 26,
                  child: CircularProgressIndicator(strokeWidth: 2.5, color: Colors.white),
                ),
              ),
            ),

          // video badge
          if (asset.isVideo)
            Positioned(
              top: 12,
              left: 12,
              child: Container(
                padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
                decoration: BoxDecoration(
                  color: Colors.black.withValues(alpha: 0.6),
                  borderRadius: BorderRadius.circular(20),
                  border: Border.all(color: Colors.white.withValues(alpha: 0.2)),
                ),
                child: Row(mainAxisSize: MainAxisSize.min, children: [
                  const Icon(Icons.videocam_rounded, size: 14, color: Colors.white),
                  const SizedBox(width: 4),
                  Text(formatDuration(asset.duration),
                      style: const TextStyle(color: Colors.white, fontSize: 11, fontWeight: FontWeight.w700)),
                ]),
              ),
            ),

          // favorite indicator dot on image (top right) when favorite
          if (asset.isFavorite)
            Positioned(
              top: 12,
              right: 12,
              child: Container(
                width: 32,
                height: 32,
                decoration: BoxDecoration(
                  color: const Color(0xFFFF3B5C),
                  shape: BoxShape.circle,
                  boxShadow: [BoxShadow(color: Colors.black.withValues(alpha: 0.3), blurRadius: 8)],
                ),
                child: const Icon(Icons.favorite_rounded, size: 16, color: Colors.white),
              ),
            ),

          // bottom gradient + info row
          Positioned(
            bottom: 0,
            left: 0,
            right: 0,
            child: Container(
              decoration: BoxDecoration(
                gradient: LinearGradient(
                  begin: Alignment.topCenter,
                  end: Alignment.bottomCenter,
                  colors: [Colors.transparent, Colors.black.withValues(alpha: 0.72)],
                ),
              ),
              padding: const EdgeInsets.fromLTRB(14, 28, 14, 12),
              child: Row(children: [
                Expanded(
                  child: Column(crossAxisAlignment: CrossAxisAlignment.start, mainAxisSize: MainAxisSize.min, children: [
                    Text(asset.originalFileName,
                        style: const TextStyle(color: Colors.white, fontWeight: FontWeight.w700, fontSize: 13),
                        overflow: TextOverflow.ellipsis,
                        maxLines: 1),
                    const SizedBox(height: 2),
                    Row(children: [
                      const Icon(Icons.calendar_today_rounded, size: 11, color: Colors.white70),
                      const SizedBox(width: 4),
                      Text(dateLabel, style: const TextStyle(color: Colors.white70, fontSize: 11)),
                      if (asset.exifInfo?.make != null) ...[
                        const SizedBox(width: 8),
                        const Icon(Icons.camera_alt_rounded, size: 11, color: Colors.white70),
                        const SizedBox(width: 4),
                        Flexible(
                          child: Text(
                            [asset.exifInfo?.make, asset.exifInfo?.model].whereType<String>().join(' '),
                            style: const TextStyle(color: Colors.white70, fontSize: 11),
                            overflow: TextOverflow.ellipsis,
                          ),
                        ),
                      ],
                    ]),
                  ]),
                ),
                const SizedBox(width: 10),
                if (asset.isImage && onSave != null) ...[
                  _circleBtn(
                    key: const Key('swipe-card-save-button'),
                    icon: Icons.download_rounded,
                    color: Colors.white,
                    bg: Colors.white.withValues(alpha: 0.18),
                    busy: saveBusy,
                    tooltip: saveBusy ? 'Saving picture…' : 'Save picture to device',
                    semanticLabel: 'Save picture to device',
                    onTap: saveBusy ? null : onSave,
                  ),
                  const SizedBox(width: 8),
                ],
                _circleBtn(
                  icon: asset.isFavorite ? Icons.favorite_rounded : Icons.favorite_border_rounded,
                  color: asset.isFavorite ? const Color(0xFFFF3B5C) : Colors.white,
                  bg: asset.isFavorite ? Colors.white : Colors.white.withValues(alpha: 0.18),
                  onTap: onFavoriteToggle,
                ),
                const SizedBox(width: 8),
                _circleBtn(
                  icon: Icons.info_outline_rounded,
                  color: Colors.white,
                  bg: Colors.white.withValues(alpha: 0.18),
                  onTap: onInfo,
                ),
              ]),
            ),
          ),
        ]),
      ),
    );
  }

  Widget _playOverlay() {
    return Center(
      child: Container(
        width: 56,
        height: 56,
        decoration: BoxDecoration(
          color: Colors.black.withValues(alpha: 0.45),
          shape: BoxShape.circle,
          border: Border.all(color: Colors.white.withValues(alpha: 0.8), width: 1.5),
        ),
        child: const Icon(Icons.play_arrow_rounded, color: Colors.white, size: 32),
      ),
    );
  }

  Widget _circleBtn({
    Key? key,
    required IconData icon,
    required Color color,
    required Color bg,
    VoidCallback? onTap,
    bool busy = false,
    String? tooltip,
    String? semanticLabel,
  }) {
    Widget button = Material(
      color: bg,
      shape: const CircleBorder(),
      child: InkWell(
        customBorder: const CircleBorder(),
        onTap: onTap,
        child: Container(
          width: 40,
          height: 40,
          alignment: Alignment.center,
          child: busy
              ? SizedBox(
                  width: 18,
                  height: 18,
                  child: CircularProgressIndicator(strokeWidth: 2, color: color),
                )
              : Icon(icon, size: 18, color: color),
        ),
      ),
    );
    if (semanticLabel != null || tooltip != null) {
      button = Semantics(
        button: true,
        enabled: onTap != null,
        label: semanticLabel ?? tooltip,
        child: button,
      );
    }
    if (tooltip != null) {
      button = Tooltip(message: tooltip, child: button);
    }
    return KeyedSubtree(key: key, child: button);
  }

  String _formatDate(String raw) {
    if (raw.isEmpty) return '';
    try {
      final d = DateTime.parse(raw);
      const months = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
      return '${months[d.month - 1]} ${d.day}, ${d.year}';
    } catch (_) {
      return raw.length > 10 ? raw.substring(0, 10) : raw;
    }
  }
}
