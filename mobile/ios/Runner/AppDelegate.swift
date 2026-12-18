import Flutter
import UIKit

@main
@objc class AppDelegate: FlutterAppDelegate, FlutterImplicitEngineDelegate {
  private var nativeSession: NativeSessionBridge?

  /// Forwards application launch to Flutter.
  override func application(
    _ application: UIApplication,
    didFinishLaunchingWithOptions launchOptions: [UIApplication.LaunchOptionsKey: Any]?
  ) -> Bool {
    return super.application(application, didFinishLaunchingWithOptions: launchOptions)
  }

  /// Registers plugins and retains the native session channel bridge.
  func didInitializeImplicitFlutterEngine(_ engineBridge: FlutterImplicitEngineBridge) {
    GeneratedPluginRegistrant.register(with: engineBridge.pluginRegistry)
    if let registrar = engineBridge.pluginRegistry.registrar(forPlugin: "NativeSessionBridge") {
      ProsodySceneDelegate.connect(registrar.messenger())
      nativeSession = NativeSessionBridge(messenger: registrar.messenger())
    }
  }
}

/// Keep sign-in URLs out of Flutter's navigation stack and restoration data.
final class ProsodySceneDelegate: FlutterSceneDelegate {
  private static var pending: String?
  private static var channel: FlutterMethodChannel?

  static func connect(_ messenger: FlutterBinaryMessenger) {
    let links = FlutterMethodChannel(name: "run.prosody/associated_links", binaryMessenger: messenger)
    channel = links
    links.setMethodCallHandler { call, result in
      guard call.method == "take" else { result(FlutterMethodNotImplemented); return }
      let url = pending
      pending = nil
      result(url)
    }
  }

  private func receive(_ activity: NSUserActivity, initial: Bool) -> Bool {
    guard activity.activityType == NSUserActivityTypeBrowsingWeb,
          let url = activity.webpageURL, url.scheme == "https",
          url.host == "api.prosody.chat", url.path == "/magic-link",
          url.absoluteString.utf8.count < 2048 else { return false }
    if initial || Self.channel == nil {
      Self.pending = url.absoluteString
    } else {
      Self.channel?.invokeMethod("link", arguments: url.absoluteString)
    }
    return true
  }

  override func scene(_ scene: UIScene, willConnectTo session: UISceneSession,
                      options connectionOptions: UIScene.ConnectionOptions) {
    for activity in connectionOptions.userActivities where receive(activity, initial: true) { break }
    super.scene(scene, willConnectTo: session, options: connectionOptions)
  }

  override func scene(_ scene: UIScene, continue userActivity: NSUserActivity) {
    if !receive(userActivity, initial: false) { super.scene(scene, continue: userActivity) }
  }
}
