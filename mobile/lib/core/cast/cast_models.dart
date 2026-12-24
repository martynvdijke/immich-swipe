/// State of the Cast session as reported by the platform channel.
enum CastConnectionState { idle, connecting, connected, failed }

CastConnectionState castConnectionStateFromWire(Object? value) {
  switch (value) {
    case 'connecting':
      return CastConnectionState.connecting;
    case 'connected':
      return CastConnectionState.connected;
    case 'failed':
      return CastConnectionState.failed;
    case 'idle':
    default:
      return CastConnectionState.idle;
  }
}

/// A Cast-capable route discovered by the platform.
class CastDevice {
  const CastDevice({required this.id, required this.name});

  final String id;
  final String name;

  factory CastDevice.fromMap(Object? raw) {
    if (raw is! Map) return const CastDevice(id: '', name: '');
    final id = raw['id']?.toString() ?? '';
    final name = raw['name']?.toString().trim() ?? '';
    return CastDevice(id: id, name: name.isEmpty ? 'Cast device' : name);
  }

  @override
  bool operator ==(Object other) =>
      other is CastDevice && other.id == id && other.name == name;

  @override
  int get hashCode => Object.hash(id, name);

  @override
  String toString() => 'CastDevice($id, $name)';
}

/// Session snapshot received from the `state` event channel.
class CastSessionStatus {
  const CastSessionStatus({
    this.state = CastConnectionState.idle,
    this.deviceName = '',
    this.error = '',
  });

  final CastConnectionState state;
  final String deviceName;
  final String error;

  factory CastSessionStatus.fromMap(Object? raw) {
    if (raw is! Map) return const CastSessionStatus();
    return CastSessionStatus(
      state: castConnectionStateFromWire(raw['state'] ?? raw['status']),
      deviceName: raw['deviceName']?.toString() ?? '',
      error: raw['error']?.toString() ?? '',
    );
  }

  @override
  bool operator ==(Object other) =>
      other is CastSessionStatus &&
      other.state == state &&
      other.deviceName == deviceName &&
      other.error == error;

  @override
  int get hashCode => Object.hash(state, deviceName, error);
}

/// Playback snapshot from the `media_status` event channel.
class CastMediaStatus {
  const CastMediaStatus({
    this.playerState = 'idle',
    this.isPlaying = false,
    this.currentTime = 0,
    this.duration = 0,
  });

  final String playerState;
  final bool isPlaying;
  final double currentTime;
  final double duration;

  factory CastMediaStatus.fromMap(Object? raw) {
    if (raw is! Map) return const CastMediaStatus();
    return CastMediaStatus(
      playerState: raw['playerState']?.toString() ?? 'idle',
      isPlaying: raw['isPlaying'] == true,
      currentTime: _asDouble(raw['currentTime']),
      duration: _asDouble(raw['duration']),
    );
  }

  static double _asDouble(Object? value) {
    if (value is num) return value.toDouble();
    if (value is String) return double.tryParse(value) ?? 0;
    return 0;
  }
}

/// A single image to display on the Default Media Receiver.
class CastMediaRequest {
  const CastMediaRequest({
    required this.url,
    required this.contentType,
    this.title = '',
    this.subtitle = '',
    this.isVideo = false,
  });

  final String url;
  final String contentType;
  final String title;
  final String subtitle;
  final bool isVideo;

  Map<String, Object?> toMap() => {
    'url': url,
    'contentType': contentType,
    'title': title,
    'subtitle': subtitle,
    'isVideo': isVideo,
  };

  @override
  bool operator ==(Object other) =>
      other is CastMediaRequest &&
      other.url == url &&
      other.contentType == contentType &&
      other.title == title &&
      other.subtitle == subtitle &&
      other.isVideo == isVideo;

  @override
  int get hashCode => Object.hash(url, contentType, title, subtitle, isVideo);
}

/// The immutable snapshot the UI watches.
class CastState {
  const CastState({
    this.available = false,
    this.initialized = false,
    this.devices = const [],
    this.session = const CastSessionStatus(),
    this.mediaStatus,
    this.error = '',
    this.errorSeq = 0,
  });

  final bool available;
  final bool initialized;
  final List<CastDevice> devices;
  final CastSessionStatus session;
  final CastMediaStatus? mediaStatus;
  final String error;
  final int errorSeq;

  bool get isConnected => session.state == CastConnectionState.connected;

  CastState copyWith({
    bool? available,
    bool? initialized,
    List<CastDevice>? devices,
    CastSessionStatus? session,
    CastMediaStatus? mediaStatus,
    bool clearMediaStatus = false,
    String? error,
    int? errorSeq,
  }) {
    return CastState(
      available: available ?? this.available,
      initialized: initialized ?? this.initialized,
      devices: devices ?? this.devices,
      session: session ?? this.session,
      mediaStatus: clearMediaStatus ? null : (mediaStatus ?? this.mediaStatus),
      error: error ?? this.error,
      errorSeq: errorSeq ?? this.errorSeq,
    );
  }
}
