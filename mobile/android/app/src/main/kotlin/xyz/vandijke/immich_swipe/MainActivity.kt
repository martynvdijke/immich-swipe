package xyz.vandijke.immich_swipe

import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine
import xyz.vandijke.immich_swipe.cast.CastBridge

class MainActivity : FlutterActivity() {
    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        super.configureFlutterEngine(flutterEngine)
        CastBridge.attach(this, flutterEngine.dartExecutor.binaryMessenger)
    }
}
