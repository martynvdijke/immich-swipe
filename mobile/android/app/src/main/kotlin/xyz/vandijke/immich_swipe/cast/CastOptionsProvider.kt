package xyz.vandijke.immich_swipe.cast

import android.content.Context
import com.google.android.gms.cast.framework.CastOptions
import com.google.android.gms.cast.framework.OptionsProvider
import com.google.android.gms.cast.framework.SessionProvider
import xyz.vandijke.immich_swipe.R

internal const val DEFAULT_RECEIVER_APP_ID = "CC1AD845"

/** Resolves the receiver application ID, defaulting to the Default Media Receiver. */
internal fun resolveReceiverAppId(context: Context): String {
    val configured = try {
        context.getString(R.string.cast_receiver_app_id)
    } catch (_: Exception) {
        ""
    }
    return configured.trim().ifEmpty { DEFAULT_RECEIVER_APP_ID }
}

/**
 * Cast SDK options provider. The receiver ID comes from the generated
 * `cast_receiver_app_id` string resource, which the Gradle build fills from
 * the `CAST_RECEIVER_APP_ID` environment variable or Gradle property.
 */
class CastOptionsProvider : OptionsProvider {
    override fun getCastOptions(context: Context): CastOptions {
        return CastOptions.Builder()
            .setReceiverApplicationId(resolveReceiverAppId(context))
            .setStopReceiverApplicationWhenEndingSession(true)
            .build()
    }

    override fun getAdditionalSessionProviders(context: Context): List<SessionProvider>? = null
}
