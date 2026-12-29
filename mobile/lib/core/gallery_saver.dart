import 'dart:typed_data';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:gal/gal.dart';

/// Saves picture [bytes] to the device gallery under [name], which is the file
/// name without extension (the gallery derives the extension from the bytes).
typedef GalleryImageSaver = Future<void> Function(Uint8List bytes, String name);

/// Storage permission was refused, so nothing could be written to the gallery.
class GalleryPermissionDeniedException implements Exception {
  const GalleryPermissionDeniedException();

  @override
  String toString() => 'Storage permission is required to save pictures.';
}

/// File name for a saved picture: the original file name without its
/// extension, sanitised for the gallery, falling back to the asset id.
String galleryImageName(String originalFileName, String assetId) {
  final trimmed = originalFileName.trim();
  final dot = trimmed.lastIndexOf('.');
  final base = dot >= 0 ? trimmed.substring(0, dot) : trimmed;
  final safe = base.replaceAll(RegExp(r'[^A-Za-z0-9._-]'), '_');
  return safe.isEmpty ? 'immich_${assetId.replaceAll(RegExp(r'[^A-Za-z0-9._-]'), '_')}' : safe;
}

/// A short, user-facing reason for a failed save (no platform exception noise).
String describeGallerySaveError(Object error) {
  if (error is GalleryPermissionDeniedException) return error.toString();
  if (error is GalException) {
    return switch (error.type) {
      GalExceptionType.permissionDenied => 'Storage permission is required to save pictures.',
      GalExceptionType.notEnoughSpace => 'There is not enough space on this device.',
      GalExceptionType.notSupportedFormat => 'This picture format is not supported.',
      GalExceptionType.unexpected => 'The gallery could not save this picture.',
    };
  }
  return error.toString();
}

/// Writes [bytes] to the device gallery.
///
/// Gal asks for the storage permission on Android 9 and below when needed;
/// Android 10+ writes through MediaStore. The explicit check first lets us
/// report a refusal clearly instead of relying on the platform call to fail.
Future<void> saveImageBytesToGallery(Uint8List bytes, String name) async {
  if (!await Gal.hasPermission()) {
    final granted = await Gal.requestPermission();
    if (!granted) throw const GalleryPermissionDeniedException();
  }
  await Gal.putImageBytes(bytes, name: name);
}

/// Overridable seam so tests can observe or fail gallery saves without
/// touching platform channels.
final galleryImageSaverProvider = Provider<GalleryImageSaver>(
  (ref) => saveImageBytesToGallery,
);
