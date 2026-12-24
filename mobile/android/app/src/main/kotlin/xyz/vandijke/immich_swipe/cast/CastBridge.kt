package xyz.vandijke.immich_swipe.cast

import android.content.Context
import android.util.Log
import androidx.mediarouter.media.MediaRouteSelector
import androidx.mediarouter.media.MediaRouter
import com.google.android.gms.cast.CastMediaControlIntent
import com.google.android.gms.cast.MediaInfo
import com.google.android.gms.cast.MediaLoadRequestData
import com.google.android.gms.cast.MediaMetadata
import com.google.android.gms.cast.MediaStatus
import com.google.android.gms.cast.framework.CastContext
import com.google.android.gms.cast.framework.CastSession
import com.google.android.gms.cast.framework.SessionManager
import com.google.android.gms.cast.framework.SessionManagerListener
import com.google.android.gms.cast.framework.media.RemoteMediaClient
import com.google.android.gms.common.ConnectionResult
import com.google.android.gms.common.GoogleApiAvailability
import io.flutter.embedding.android.FlutterActivity
import io.flutter.plugin.common.BinaryMessenger
import io.flutter.plugin.common.EventChannel
import io.flutter.plugin.common.MethodCall
import io.flutter.plugin.common.MethodChannel

/**
 * Small platform channel exposing Chromecast via the Cast SDK and the
 * Default Media Receiver. No Cast UI widgets are used: the Flutter app owns
 * the device sheet and drives route discovery/selection directly.
 */
class CastBridge private constructor(
    private val activity: FlutterActivity,
    messenger: BinaryMessenger,
) : MethodChannel.MethodCallHandler {

    private var castContext: CastContext? = null
    private var sessionManager: SessionManager? = null
    private var mediaRouter: MediaRouter? = null
    private var routeSelector: MediaRouteSelector? = null
    private var currentSession: CastSession? = null
    private var currentState = "idle"
    private var currentDeviceName = ""
    private var available = false
    private var discovering = false

    private var devicesSink: EventChannel.EventSink? = null
    private var stateSink: EventChannel.EventSink? = null
    private var mediaStatusSink: EventChannel.EventSink? = null

    private val methodChannel = MethodChannel(messenger, METHOD_CHANNEL)
    private val devicesChannel = EventChannel(messenger, DEVICES_CHANNEL)
    private val stateChannel = EventChannel(messenger, STATE_CHANNEL)
    private val mediaStatusChannel = EventChannel(messenger, MEDIA_STATUS_CHANNEL)

    private val routeCallback = object : MediaRouter.Callback() {
        override fun onRouteAdded(router: MediaRouter, route: MediaRouter.RouteInfo) {
            publishDevices()
        }

        override fun onRouteRemoved(router: MediaRouter, route: MediaRouter.RouteInfo) {
            publishDevices()
        }

        override fun onRouteChanged(router: MediaRouter, route: MediaRouter.RouteInfo) {
            publishDevices()
        }
    }

    private val remoteMediaCallback = object : RemoteMediaClient.Callback() {
        override fun onStatusUpdated() {
            publishMediaStatus()
        }
    }

    private val sessionListener = object : SessionManagerListener<CastSession> {
        override fun onSessionStarted(session: CastSession, sessionId: String) {
            onConnected(session)
        }

        override fun onSessionResumed(session: CastSession, wasSuspended: Boolean) {
            onConnected(session)
        }

        override fun onSessionStarting(session: CastSession) {
            currentState = "connecting"
            currentDeviceName = session.castDevice?.friendlyName ?: currentDeviceName
            publishState(currentState, currentDeviceName, "")
        }

        override fun onSessionResuming(session: CastSession, sessionId: String) {
            currentState = "connecting"
            currentDeviceName = session.castDevice?.friendlyName ?: currentDeviceName
            publishState(currentState, currentDeviceName, "")
        }

        override fun onSessionEnding(session: CastSession) {
            publishState("idle", "", "")
        }

        override fun onSessionEnded(session: CastSession, sessionId: Int) {
            detachSession()
            publishState("idle", "", "")
        }

        override fun onSessionStartFailed(session: CastSession, error: Int) {
            detachSession()
            publishState("failed", "", "Could not start casting session (code $error)")
        }

        override fun onSessionResumeFailed(session: CastSession, error: Int) {
            detachSession()
            publishState("failed", "", "Could not resume casting session (code $error)")
        }

        override fun onSessionSuspended(session: CastSession, reason: Int) {
            // Keep the session: it can resume when the device returns.
        }
    }

    init {
        methodChannel.setMethodCallHandler(this)
        devicesChannel.setStreamHandler(object : EventChannel.StreamHandler {
            override fun onListen(arguments: Any?, events: EventChannel.EventSink?) {
                devicesSink = events
                publishDevices()
            }

            override fun onCancel(arguments: Any?) {
                devicesSink = null
            }
        })
        stateChannel.setStreamHandler(object : EventChannel.StreamHandler {
            override fun onListen(arguments: Any?, events: EventChannel.EventSink?) {
                stateSink = events
                events?.success(
                    mapOf(
                        "state" to currentState,
                        "deviceName" to currentDeviceName,
                        "error" to "",
                    )
                )
            }

            override fun onCancel(arguments: Any?) {
                stateSink = null
            }
        })
        mediaStatusChannel.setStreamHandler(object : EventChannel.StreamHandler {
            override fun onListen(arguments: Any?, events: EventChannel.EventSink?) {
                mediaStatusSink = events
                publishMediaStatus()
            }

            override fun onCancel(arguments: Any?) {
                mediaStatusSink = null
            }
        })
        initialize()
    }

    private fun initialize() {
        try {
            val status = GoogleApiAvailability.getInstance()
                .isGooglePlayServicesAvailable(activity)
            if (status != ConnectionResult.SUCCESS) {
                Log.i(TAG, "Google Play services unavailable ($status); Cast disabled")
                available = false
                return
            }
            val context = activity.applicationContext
            val ctx = CastContext.getSharedInstance(context)
            castContext = ctx
            val manager = ctx.sessionManager
            sessionManager = manager
            manager.addSessionManagerListener(sessionListener, CastSession::class.java)

            val receiverId = resolveReceiverAppId(context)
            val selector = MediaRouteSelector.Builder()
                .addControlCategory(CastMediaControlIntent.categoryForCast(receiverId))
                .build()
            routeSelector = selector
            mediaRouter = MediaRouter.getInstance(context)

            available = true

            val existing = manager.currentCastSession
            if (existing != null && existing.isConnected) {
                onConnected(existing)
            } else {
                currentState = "idle"
            }
        } catch (error: Exception) {
            Log.w(TAG, "Cast initialization failed; Cast disabled", error)
            available = false
        }
    }

    private fun onConnected(session: CastSession) {
        detachSession()
        currentSession = session
        session.remoteMediaClient?.registerCallback(remoteMediaCallback)
        currentState = "connected"
        currentDeviceName = session.castDevice?.friendlyName ?: ""
        publishState(currentState, currentDeviceName, "")
        publishMediaStatus()
    }

    private fun detachSession() {
        currentSession?.remoteMediaClient?.unregisterCallback(remoteMediaCallback)
        currentSession = null
    }

    override fun onMethodCall(call: MethodCall, result: MethodChannel.Result) {
        when (call.method) {
            "isAvailable" -> result.success(available)
            "startDiscovery" -> {
                if (!available) {
                    result.success(null)
                    return
                }
                startDiscovery()
                result.success(null)
            }
            "stopDiscovery" -> {
                stopDiscovery()
                result.success(null)
            }
            "selectDevice" -> {
                val deviceId = call.argument<String>("deviceId")
                if (!available || deviceId.isNullOrBlank()) {
                    result.error("cast_unavailable", "Cast is not available", null)
                    return
                }
                selectDevice(deviceId)
                result.success(null)
            }
            "disconnect" -> {
                if (available) {
                    sessionManager?.endCurrentSession(true)
                    detachSession()
                    publishState("idle", "", "")
                }
                result.success(null)
            }
            "loadMedia" -> {
                val url = call.argument<String>("url")
                val contentType = call.argument<String>("contentType")
                val title = call.argument<String>("title")
                val subtitle = call.argument<String>("subtitle")
                val isVideo = call.argument<Boolean>("isVideo") ?: false
                if (url.isNullOrBlank() || contentType.isNullOrBlank()) {
                    result.error("bad_args", "url and contentType are required", null)
                    return
                }
                if (!available) {
                    result.error("cast_unavailable", "Cast is not available", null)
                    return
                }
                try {
                    loadMedia(url, contentType, title ?: "Immich", subtitle ?: "", isVideo)
                    result.success(null)
                } catch (error: Exception) {
                    result.error("load_failed", "Could not load media: ${error.message}", null)
                }
            }
            else -> result.notImplemented()
        }
    }

    private fun startDiscovery() {
        val router = mediaRouter ?: return
        val selector = routeSelector ?: return
        if (!discovering) {
            discovering = true
            router.addCallback(
                selector,
                routeCallback,
                MediaRouter.CALLBACK_FLAG_REQUEST_DISCOVERY,
            )
        }
        publishDevices()
    }

    private fun stopDiscovery() {
        val router = mediaRouter ?: return
        if (discovering) {
            router.removeCallback(routeCallback)
            discovering = false
        }
        devicesSink?.success(emptyList<Map<String, Any?>>())
    }

    private fun selectDevice(deviceId: String) {
        val router = mediaRouter ?: return
        val selector = routeSelector ?: return
        val route = router.routes.firstOrNull {
            it.id == deviceId && it.matchesSelector(selector)
        }
        if (route == null) {
            publishState(currentState, currentDeviceName, "That Cast device is no longer available")
            return
        }
        router.selectRoute(route)
    }

    private fun loadMedia(
        url: String,
        contentType: String,
        title: String,
        subtitle: String,
        isVideo: Boolean,
    ) {
        val session = currentSession
        val client = session?.remoteMediaClient
        if (session == null || !session.isConnected || client == null) {
            publishState(currentState, currentDeviceName, "Not connected to a Cast device")
            return
        }
        val metadata = MediaMetadata(
            if (isVideo) MediaMetadata.MEDIA_TYPE_MOVIE else MediaMetadata.MEDIA_TYPE_PHOTO
        ).apply {
            putString(MediaMetadata.KEY_TITLE, title.ifBlank { "Immich" })
            if (subtitle.isNotBlank()) {
                putString(MediaMetadata.KEY_SUBTITLE, subtitle)
            }
        }
        val mediaInfo = MediaInfo.Builder(url)
            .setStreamType(MediaInfo.STREAM_TYPE_BUFFERED)
            .setContentType(contentType)
            .setMetadata(metadata)
            .build()
        val request = MediaLoadRequestData.Builder()
            .setMediaInfo(mediaInfo)
            .setAutoplay(true)
            .build()
        client.load(request).setResultCallback { loadResult ->
            if (loadResult == null || !loadResult.status.isSuccess) {
                publishState(
                    currentState,
                    currentDeviceName,
                    "Could not display this item on the Cast device",
                )
            }
        }
    }

    private fun publishDevices() {
        val sink = devicesSink ?: return
        if (!discovering) {
            sink.success(emptyList<Map<String, Any?>>())
            return
        }
        val router = mediaRouter ?: return
        val selector = routeSelector ?: return
        val devices = router.routes
            .filter { it.matchesSelector(selector) }
            .map { route ->
                mapOf(
                    "id" to route.id,
                    "name" to route.name,
                )
            }
        sink.success(devices)
    }

    private fun publishState(state: String, deviceName: String, error: String) {
        currentState = state
        currentDeviceName = deviceName
        stateSink?.success(
            mapOf(
                "state" to state,
                "deviceName" to deviceName,
                "error" to error,
            )
        )
    }

    private fun publishMediaStatus() {
        val sink = mediaStatusSink ?: return
        val client = currentSession?.remoteMediaClient ?: return
        val playerState = when (client.playerState) {
            MediaStatus.PLAYER_STATE_IDLE -> "idle"
            MediaStatus.PLAYER_STATE_BUFFERING -> "buffering"
            MediaStatus.PLAYER_STATE_PLAYING -> "playing"
            MediaStatus.PLAYER_STATE_PAUSED -> "paused"
            else -> "unknown"
        }
        sink.success(
            mapOf(
                "playerState" to playerState,
                "isPlaying" to (client.playerState == MediaStatus.PLAYER_STATE_PLAYING),
                "currentTime" to client.approximateStreamPosition / 1000.0,
                "duration" to client.streamDuration / 1000.0,
            )
        )
    }

    companion object {
        private const val TAG = "CastBridge"
        const val METHOD_CHANNEL = "xyz.vandijke.immich_swipe.cast"
        const val DEVICES_CHANNEL = "xyz.vandijke.immich_swipe.cast/devices"
        const val STATE_CHANNEL = "xyz.vandijke.immich_swipe.cast/state"
        const val MEDIA_STATUS_CHANNEL = "xyz.vandijke.immich_swipe.cast/media_status"

        @Volatile
        private var instance: CastBridge? = null

        /** Attaches the bridge to a Flutter engine. Idempotent per process. */
        fun attach(activity: FlutterActivity, messenger: BinaryMessenger): CastBridge {
            val bridge = CastBridge(activity, messenger)
            instance = bridge
            return bridge
        }
    }
}
