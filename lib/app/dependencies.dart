import '../features/downloads/data/android_public_download_storage.dart';
import '../features/downloads/data/ios_download_photos_exporter.dart';
import '../bilisail_source/data_adapter.dart';
import '../bilisail_source/browser_login.dart';
import 'video_card_watch_later.dart';

import 'dart:async';

import '../core/platform/app_request_device.dart';
import '../core/platform/live_network.dart';
import '../core/platform/playback_audio_focus.dart';
import '../core/platform/go_backend_process.dart';
import '../core/platform/extension_pairing_config.dart';

import 'dart:io';

import 'package:bili_api/bili_api.dart';
import 'package:bili_player/bili_player.dart';
import 'package:flutter/widgets.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:path/path.dart' as path;
import 'package:path_provider/path_provider.dart';

import '../core/network/api_requests.dart';
import '../core/network/web_device_store.dart';
import '../domain/media_cdn.dart';
import '../domain/audio_quality.dart';
import '../core/logging/playback_diagnostic_log.dart';
import '../core/logging/core_diagnostic_log.dart';
import '../core/platform/log_archive_storage.dart';
import '../features/settings/application/log_export_controller.dart';
import '../features/settings/data/diagnostic_log_export_repository.dart';
import '../core/platform/window_service.dart';
import '../core/platform/app_icon_service.dart';
import '../core/platform/audio_service_media_controls.dart';
import '../core/platform/system_media_controls.dart';
import '../core/platform/detached_playback_window.dart';
import '../core/platform/file_access_service.dart';
import '../features/comments/application/comment_image_saver.dart';
import '../features/comments/data/comment_image_file.dart';
import '../features/comments/data/comment_image_picker.dart';
import '../features/dynamic/application/dynamic_topic_controller.dart';
import '../features/dynamic/data/api_dynamic_topic_repository.dart';
import '../features/downloads/application/download_controller.dart';
import '../features/downloads/data/api_download_source_repository.dart';
import '../features/downloads/data/sqlite_download_repository.dart';
import '../features/downloads/data/download_file_store.dart';
import '../features/downloads/data/native_download_muxer.dart';
import '../features/downloads/data/http_download_transfer.dart';
import '../features/downloads/data/mobile_download_execution.dart';
import '../features/playback/data/offline_playback_repository.dart';
import '../features/video/application/featured_video_preparation.dart';
import '../core/platform/external_links.dart';
import '../core/platform/system_font_catalog.dart';
import '../core/storage/app_database.dart';
import '../core/storage/credential_store.dart';
import '../core/storage/image_byte_cache.dart';
import '../core/presentation/app_image_provider.dart';
import '../features/auth/application/auth_controller.dart';
import '../features/auth/application/browser_login_import.dart';
import '../features/auth/domain/auth_repository.dart';
import '../features/auth/application/account_overview_controller.dart';
import '../features/auth/data/api_account_overview_repository.dart';
import '../features/messages/application/messages_controller.dart';
import '../features/messages/application/message_center_controller.dart';
import '../features/messages/application/message_image_picker.dart';
import '../features/messages/domain/message_composer.dart';
import '../features/messages/data/api_message_center_repository.dart';
import '../features/messages/data/api_message_repository.dart';
import '../features/image_viewer/application/image_viewer_controller.dart';
import '../features/image_viewer/data/network_original_image_repository.dart';
import '../core/platform/image_export_service.dart';
import '../features/auth/data/session_repository.dart';
import '../features/profile/application/profile_controller.dart';
import '../features/profile/data/api_profile_repository.dart';
import '../features/feed/application/feed_controller.dart';
import '../features/feed/data/api_feed_repository.dart';
import '../features/feed/data/app_recommendation_identity_store.dart';
import '../features/feed/application/app_recommendation_identity.dart';
import '../features/bili_recommendation/application/bili_recommendation_controller.dart';
import '../features/bili_recommendation/data/go_bili_recommendation_repository.dart';
import '../features/bili_recommendation/data/bili_extension_pairing_store.dart';
import '../features/feed/application/home_controller.dart';
import '../features/feed/application/watch_later_removal_controller.dart';
import '../features/feed/data/api_home_repository.dart';
import '../features/feed/application/favorite_folder_controller.dart';
import '../features/feed/data/api_favorite_folder_repository.dart';
import '../features/search/application/search_controller.dart';
import '../features/search/application/search_discovery_controller.dart';
import '../features/search/data/search_discovery_repository.dart';
import '../features/search/data/api_search_repository.dart';
import '../features/video/application/video_controller.dart';
import '../features/video/application/interactive_video_controller.dart';
import '../features/video/application/video_card_controller.dart';
import '../features/video/application/video_card_preview_playback.dart';
import '../features/video/application/video_actions_controller.dart';
import '../features/video/data/api_video_actions_repository.dart';
import '../features/video/application/video_author_controller.dart';
import '../features/video/data/api_video_author_repository.dart';
import '../features/video/application/collection_subscription_controller.dart';
import '../features/video/data/api_collection_subscription_repository.dart';
import '../features/video/application/video_comments_controller.dart';
import '../features/comments/data/api_comments_repository.dart';
import '../features/comments/application/comments_controller.dart';
import '../shared/application/bilibili_link_resolver.dart';
import '../shared/data/public_bilibili_link_repository.dart';
import '../features/article/application/article_provider.dart';
import '../features/article/data/api_article_repository.dart';
import '../features/dynamic/application/dynamic_actions_controller.dart';
import '../features/dynamic/data/api_dynamic_repository.dart';
import '../features/dynamic/application/dynamic_composer_controller.dart';
import '../features/dynamic/data/api_dynamic_composer_repository.dart';
import '../core/platform/local_image_picker.dart';
import '../features/playback/data/api_sponsor_repository.dart';
import '../features/video/data/api_video_repository.dart';
import '../features/video/application/video_extras_controller.dart';
import '../features/video/data/api_video_extras_repository.dart';
import '../features/library/application/library_controller.dart';
import '../features/library/data/sqlite_library_repository.dart';
import '../features/library/data/api_library_repository.dart';
import '../features/playback/application/playback_session.dart';
import '../features/playback/application/featured_prepared_engine.dart';
import '../features/playback/application/playback_manager.dart';
import '../features/playback/application/playback_rate_memory.dart';
import '../features/playback/application/playback_volume_memory.dart';
import '../features/playback/application/playback_listening_mode.dart';
import '../features/playback/data/api_playback_repository.dart';
import '../features/playback/data/api_video_preview_repository.dart';
import '../features/playback/data/api_playback_history_repository.dart';
import '../features/playback/data/api_content_playback_repository.dart';
import '../features/pgc/application/pgc_controller.dart';
import '../features/pgc/application/pgc_follow_controller.dart';
import '../features/pgc/data/api_pgc_follow_repository.dart';
import '../features/pgc/data/api_pgc_repository.dart';
import '../features/pgc/data/local_pgc_resume_repository.dart';
import '../features/pgc/application/pgc_danmaku_controller.dart';
import '../features/pgc/data/api_pgc_danmaku_repository.dart';
import '../features/live/application/live_danmaku_controller.dart';
import '../features/live/data/api_live_danmaku_repository.dart';
import '../features/live/application/live_controller.dart';
import '../features/live/data/api_live_repository.dart';
import '../features/live/application/live_card_preview_controller.dart';
import '../features/playback/data/local_progress_store.dart';
import '../features/settings/application/settings_controller.dart';
import '../features/settings/application/cdn_speed_test_controller.dart';
import '../features/settings/data/api_cdn_speed_test_repository.dart';
import '../features/settings/application/app_update_controller.dart';
import '../features/settings/data/github_update_repository.dart';
import '../features/settings/data/installed_app_version.dart';
import '../features/settings/data/sqlite_update_check_store.dart';
import '../features/settings/application/system_fonts_controller.dart';
import '../features/settings/data/sqlite_settings_repository.dart';
import 'platform_defaults.dart';
import '../features/playback/application/playback_viewers_controller.dart';
import '../features/playback/application/casting_controller.dart';
import '../features/playback/data/api_cast_media_repository.dart';
import '../features/playback/data/dlna_cast_repository.dart';

class AppDependencies {
  AppDependencies._(
    this.database,
    this.requests,
    this.api,
    this.session,
    this.library,
    this.playback,
    this._playbackRepository,
    this.playbackRateMemory,
    this.playbackVolumeMemory,
    this.window,
    this.sponsorTransport,
    this.playbackLog,
    this.coreLog,
    this.images,
    this.updates,
    this.cardPreviews,
    this.settings,
    this.downloads,
    this._androidDownloadStorage,
    this.downloadSources,
    this._downloadAccountSubscription,
    this._downloadDiagnosticSubscription,
    this._appRecommendationCredentials,
    this._goBackendProcess,
    this.extensionPairingStore,
    this._extensionPairingSubscription,
    this._browserLoginImport,
  );

  final AppDatabase database;
  final ApiRequests requests;
  final BiliApiClient api;
  final SessionRepository session;
  final GoBackendProcess _goBackendProcess;
  final BiliExtensionPairingStore extensionPairingStore;
  final StreamSubscription<AuthState> _extensionPairingSubscription;
  final BrowserLoginImport? _browserLoginImport;
  final CredentialStore _appRecommendationCredentials;
  late final appRecommendationIdentity = AppRecommendationIdentityStore(
    database: database,
    credentials: _appRecommendationCredentials,
    accountScope: () => session.accountScope,
    accountChanges: session.changes,
    sessionCredentials: session,
  );
  final SqliteLibraryRepository library;
  final ApiPlaybackRepository _playbackRepository;
  final PlaybackManager playback;
  final PlaybackRateMemory playbackRateMemory;
  final PlaybackVolumeMemory playbackVolumeMemory;
  final WindowService window;
  final playbackWindow = DesktopPlaybackWindowController();
  final DioApiTransport sponsorTransport;
  final PlaybackDiagnosticLog? playbackLog;
  final CoreDiagnosticLog? coreLog;
  final StreamSubscription<Object?> _downloadDiagnosticSubscription;
  final AppImageCache images;
  final GitHubUpdateRepository updates;
  final VideoCardPreviewPlayback cardPreviews;
  final SqliteSettingsRepository settings;
  final SqliteDownloadRepository downloads;
  final AndroidPublicDownloadStorage? _androidDownloadStorage;
  final ApiDownloadSourceRepository downloadSources;
  final StreamSubscription<Object?> _downloadAccountSubscription;
  final files = const FileAccessService();
  Future<void>? _closing;
  late final logExports = DiagnosticLogExportRepository(
    logDirectory: () async =>
        coreLog?.directory ??
        playbackLog?.directory ??
        Directory(
          path.join((await getApplicationSupportDirectory()).path, 'logs'),
        ),
    flush: () async {
      await coreLog?.flush();
      await playbackLog?.flush();
    },
    metadata: () async {
      String? version;
      try {
        version = (await loadInstalledAppVersion().timeout(
          const Duration(seconds: 3),
        )).label;
      } on Exception {
        /* Still export available logs. */
      }
      return {
        'appVersion': version,
        'platform': Platform.operatingSystem,
        'osVersion': Platform.operatingSystemVersion,
        'dartVersion': Platform.version,
        'coreLoggingAvailable': coreLog != null,
        'playbackLoggingAvailable': playbackLog != null,
        ...await const LogArchiveStorage().deviceInfo(),
      };
    },
    save: (bytes, name) async {
      try {
        final location = await const LogArchiveStorage().save(bytes, name);
        coreLog?.record(CoreDiagnosticEvent.logExported);
        return location;
      } catch (error, stack) {
        coreLog?.record(
          CoreDiagnosticEvent.logExportFailed,
          error: error,
          stack: stack,
        );
        rethrow;
      }
    },
  );

  static Future<AppDependencies> create({
    CredentialStore? credentials,
    CredentialStore? appRecommendationCredentials,
    CredentialStore? goBackendCredentials,
    CredentialStore? extensionPairingCredentials,
    String? goBackendExecutablePath,
    AppDatabase? databaseOverride,
    WindowService? windowOverride,
    CoreDiagnosticLog? coreLog,
  }) async {
    initializePlayerBackend();
    final window = windowOverride ?? WindowService();
    await window.initialize();
    final database = databaseOverride ?? await AppDatabase.open();
    await database.readSetting('schema_probe');
    coreLog ??= await CoreDiagnosticLog.create();
    final requests = ApiRequests(diagnostics: coreLog);
    final images = AppImageCache(
      ImageByteCache(
        enabled: false,
        directory: () async {
          final root = await getApplicationCacheDirectory();
          return Directory(path.join(root.path, 'public_images_v1'));
        },
      ),
    );
    final webDevice = WebDeviceStore(
      SystemCredentialStore(keyPrefix: 'bilisail.web_device.v1'),
    );
    final api = BiliApiClient(
      loadAppDevice: const AppRequestDevice().load,
      sessionProvider: requests,
      prepareWebRequests: true,
      loadWebDevice: webDevice.load,
      saveWebDevice: webDevice.save,
    );
    late final SessionRepository session;
    late final AppDependencies dependencies;
    final library = SqliteLibraryRepository(
      database,
      accountScope: () => session.accountScope,
    );
    final sponsorTransport = DioApiTransport();
    final playbackLog = await PlaybackDiagnosticLog.create();
    final settings = SqliteSettingsRepository(
      database,
      defaultNavigationMode: defaultWorkspaceNavigationMode,
      defaultRecommendationSource: defaultRecommendationSource,
      defaultShortcuts: defaultShortcuts,
      defaultHighEnergyProgressEnabled: defaultHighEnergyProgressEnabled,
      defaultDanmakuArea: defaultDanmakuArea,
      defaultDanmakuFontScale: defaultDanmakuFontScale,
      defaultPlayerControlsMode: defaultPlayerControlsMode,
      defaultVideoCardHoverPlayback: defaultVideoCardHoverPlayback,
      defaultHomeCardCoverRatio: defaultHomeCardCoverRatio,
    );
    Future<MediaCdnPreference> cdnPreference() async =>
        (await settings.load()).mediaCdn;
    Future<AudioQualityPreference> audioQualityPreference() async =>
        (await settings.load()).preferredAudioQuality;
    final playbackRepository = ApiPlaybackRepository(
      api,
      requests,
      cdnPreference: cdnPreference,
      audioQualityPreference: audioQualityPreference,
      imageDimensions: images.dimensions,
    );
    final downloadSources = ApiDownloadSourceRepository(
      api,
      requests,
      accountScope: () => session.accountScope,
      cdnPreference: cdnPreference,
    );
    final androidDownloadStorage = Platform.isAndroid
        ? const AndroidPublicDownloadStorage()
        : null;
    final iosDownloadPhotos = Platform.isIOS
        ? IosDownloadPhotosExporter(coreLog)
        : null;
    late final SqliteDownloadRepository downloads;
    downloads = SqliteDownloadRepository(
      database,
      downloadSources,
      muxer: NativeDownloadMuxer(),
      setBackgroundActive: Platform.isAndroid || Platform.isIOS
          ? (active) =>
                MobileDownloadExecution.setActive(active, downloads.pauseAll)
          : null,
      transfer: Platform.isIOS
          ? const HttpDownloadTransfer(background: IosBackgroundTransfer())
          : null,
      publicStorage: androidDownloadStorage,
      requestMergedDownloadAccess: iosDownloadPhotos?.requestAccess,
      onMergedDownloadCompleted: iosDownloadPhotos?.save,
      defaultDirectory: const FileAccessService().defaultDownloadDirectory,
      files: DownloadFileStore(
        trustedDocumentsDirectory:
            const FileAccessService().trustedDownloadDocumentsDirectory,
      ),
    );
    MediaKitEngine createPlayerEngine() =>
        MediaKitEngine(onDiagnostic: playbackLog?.record);
    final featuredStandby = FeaturedPreparedEngine(
      createEngine: createPlayerEngine,
    );
    final cardPreviews = VideoCardPreviewPlayback(
      createEngine: createPlayerEngine,
    );
    String? lastDownloadSummary;
    final downloadDiagnosticSubscription = downloads.changes.listen((state) {
      final active = state.tasks.where((task) => task.active).length;
      final failed = state.tasks.where((task) => task.failure != null).length;
      final queued = state.tasks.length;
      final summary = '$active:$failed:$queued:${state.failure?.kind.name}';
      if (summary == lastDownloadSummary) return;
      lastDownloadSummary = summary;
      coreLog?.record(
        CoreDiagnosticEvent.downloadState,
        active: active,
        failed: failed,
        queued: queued,
        error: state.failure,
      );
    });
    final playbackRateMemory = PlaybackRateMemory();
    final playbackListeningMode = PlaybackListeningMode();
    final playbackVolumeMemory = PlaybackVolumeMemory(
      savedVolume: await settings.loadRememberedVolume(),
      saveVolume: settings.saveRememberedVolume,
      onSaveError: (error, stack) => FlutterError.reportError(
        FlutterErrorDetails(
          exception: error,
          stack: stack,
          library: 'playback volume persistence',
        ),
      ),
    );
    SystemMediaControls? systemMedia;
    try {
      systemMedia = await createSystemMediaControls();
    } catch (_) {
      reportSystemMediaFailure();
    }
    final audioFocus = await PlaybackAudioFocus.mobile();
    final playback = PlaybackManager(
      systemMediaControls: systemMedia,
      createSession: (sleepTimer) {
        final networkContent = ApiContentPlaybackRepository(
          PgcClient(api),
          LiveClient(api),
          requests,
          cdnPreference: cdnPreference,
          audioQualityPreference: audioQualityPreference,
        );
        final repository = OfflinePlaybackRepository(
          downloads: downloads,
          network: playbackRepository,
          networkMetadata: playbackRepository,
          networkContent: networkContent,
        );
        final engine = createPlayerEngine();
        late final PlaybackSession playbackSession;
        return playbackSession = PlaybackSession(
          audioFocus: audioFocus,
          cardPreviews: Platform.isWindows ? cardPreviews : null,
          sleepTimer: sleepTimer,
          rateMemory: playbackRateMemory,
          volumeMemory: playbackVolumeMemory,
          listeningMode: playbackListeningMode,
          sponsorRepository: ApiSponsorRepository(
            SponsorBlockClient(sponsorTransport),
          ),
          engine: engine,
          featuredStandby: featuredStandby,
          resolveFeatured: playbackRepository.resolveForFeaturedPreparation,
          repository: repository,
          historyRepository: ApiPlaybackHistoryRepository(
            PlaybackHistoryClient(api),
            requests,
            accountScope: () => session.accountScope,
          ),
          sessionEpoch: () => requests.sessionEpoch,
          metadataRepository: repository,
          contentRepository: repository.content,
          isRoomLive: networkContent.isRoomLive,
          onLiveRecovery: (generation, outcome) {
            if (playbackSession.engine case final MediaKitEngine active) {
              playbackLog?.recordLiveRecovery(
                active.diagnosticId,
                generation,
                outcome,
              );
            }
          },
          defaultLiveQuality: defaultNetworkLiveQuality,
          accountScope: () => session.accountScope,
          progress: LocalProgressStore(
            readProgress: library.resumePosition,
            writeProgress:
                (scope, video, part, position, duration, {episodeId}) =>
                    library.saveProgress(
                      scope: scope,
                      video: video,
                      part: part,
                      position: position,
                      duration: duration,
                      episodeId: episodeId,
                    ),
          ),
        );
      },
    );
    session = SessionRepository(
      loginClientFactory: () => BiliApiClient(
        loadAppDevice: const AppRequestDevice().load,
        prepareWebRequests: true,
        loadWebDevice: webDevice.load,
        saveWebDevice: webDevice.save,
      ),
      loadAppDevice: () => dependencies.appRecommendationIdentity.deviceId(),
      api: api,
      requests: requests,
      credentials: credentials ?? SystemCredentialStore(),
      onSessionChanged: (scope) async {
        try {
          await downloads.sessionChanged();
        } finally {
          await images.clearSession(scope);
          try {
            await cardPreviews.stop();
            await playback.stop();
          } finally {
            if (scope != 'guest') await database.clearPrivateHistory(scope);
          }
        }
      },
    );
    await downloads.initialize();
    var downloadAccount = (session.accountScope, requests.sessionEpoch);
    final downloadAccountSubscription = session.changes.listen((_) {
      final next = (session.accountScope, requests.sessionEpoch);
      if (next != downloadAccount) {
        downloadAccount = next;
        // The repository publishes storage errors in the queue state.
        unawaited(downloads.sessionChanged().catchError((Object _) {}));
      }
    });
    final supportDirectory = await getApplicationSupportDirectory();
    final extensionPairingStore = BiliExtensionPairingStore(
      extensionPairingCredentials ??
          SystemCredentialStore(keyPrefix: 'bilisail.extension_pairing.v1'),
    );
    ExtensionPairingConfig? extensionPairing;
    try {
      extensionPairing = await extensionPairingStore.read();
    } on Exception {
      // A missing or invalid system-secret entry leaves browser pairing off.
    }
    final goBackendProcess = await GoBackendProcess.start(
      executablePath: goBackendExecutablePath,
      credentials:
          goBackendCredentials ??
          SystemCredentialStore(keyPrefix: 'bilisail.go_backend.v1'),
      databaseDirectory: Directory(
        path.join(supportDirectory.path, 'go_backend'),
      ),
      extensionPairing: extensionPairing,
    );
    var pairingInvalidated = false;
    var browserImportRunning = false;
    void updateExtensionPairing(AuthState auth) {
      if (!identical(session.current, auth) ||
          pairingInvalidated ||
          auth.status == AuthStatus.restoring ||
          auth.isBusy ||
          auth.status == AuthStatus.waitingScan ||
          auth.status == AuthStatus.waitingConfirm ||
          auth.status == AuthStatus.waitingPasswordSms ||
          auth.status == AuthStatus.expired) {
        return;
      }
      if (browserImportRunning && auth.isSignedIn) return;
      unawaited(() async {
        final startupPairing = extensionPairing;
        final epoch = requests.sessionEpoch;
        try {
          if (!auth.isSignedIn && startupPairing != null) {
            await goBackendProcess.deactivateExtension();
          }
          final configured = await extensionPairingStore.read();
          if (epoch != requests.sessionEpoch || pairingInvalidated) return;
          if (startupPairing != null &&
              auth.isSignedIn &&
              auth.mid != startupPairing.platformAccountId) {
            pairingInvalidated = true;
            await goBackendProcess.deactivateExtension();
            await goBackendProcess.stopAfterPairingRevocation();
          }
          if (configured != null &&
              auth.isSignedIn &&
              auth.mid != configured.platformAccountId) {
            await extensionPairingStore.revokeIfCurrent(configured);
          }
          if (startupPairing == null ||
              !auth.isSignedIn ||
              pairingInvalidated) {
            return;
          }
          final nav = await requests.run(
            (context) => api.getNav(context: context),
          );
          if (nav.isLogin &&
              nav.mid == startupPairing.platformAccountId &&
              epoch == requests.sessionEpoch &&
              !pairingInvalidated) {
            await goBackendProcess.activateExtension(
              startupPairing,
              isCurrent: () =>
                  epoch == requests.sessionEpoch &&
                  identical(session.current, auth) &&
                  !pairingInvalidated,
            );
          }
        } on Exception {
          // The child starts with pairing disabled. Shut down any old binding
          // even if its stored record is unavailable during an account change.
          if (epoch == requests.sessionEpoch &&
              startupPairing != null &&
              auth.isSignedIn &&
              auth.mid != startupPairing.platformAccountId) {
            pairingInvalidated = true;
            await goBackendProcess.stopAfterPairingRevocation();
          }
        }
      }());
    }

    final extensionPairingSubscription = session.changes.listen(
      updateExtensionPairing,
    );
    final startupPairing = extensionPairing;
    final backendAddress = goBackendProcess.address;
    final browserLogin = BiliSailBrowserLogin(session);
    final browserLoginImport =
        backendAddress == null ||
            !(Platform.isWindows || Platform.isMacOS || Platform.isLinux)
        ? null
        : BrowserLoginImport(
            address: backendAddress,
            pairedMid: startupPairing?.platformAccountId,
            prepare: (mid, extensionId) async {
              final auth = session.current;
              if (auth.isSignedIn || auth.isBusy) {
                throw const BrowserCookieImportError('请先结束当前登录');
              }
              final pairing = await extensionPairingStore
                  .generateForBrowserLogin(mid, extensionId: extensionId);
              if (!identical(session.current, auth)) {
                await extensionPairingStore.revokeIfCurrent(
                  pairing.configuration,
                );
                throw const BrowserCookieImportError('登录状态已改变，请重试');
              }
              return pairing.oneTimeKey;
            },
            run: (cancellation) async {
              final auth = session.current;
              if (startupPairing == null ||
                  auth.isSignedIn ||
                  auth.isBusy ||
                  pairingInvalidated) {
                throw const BrowserCookieImportError('请先配对扩展，或结束当前登录');
              }
              final configured = await extensionPairingStore.read();
              if (configured?.deviceRecord != startupPairing.deviceRecord ||
                  !identical(session.current, auth)) {
                throw const BrowserCookieImportError('配对或登录状态已改变，请重启哔帆后重试');
              }
              var importing = false;
              browserImportRunning = true;
              final subscription = session.changes.listen((next) {
                if (!importing && !identical(next, auth)) cancellation.cancel();
                if (next.isSignedIn &&
                    next.mid != startupPairing.platformAccountId) {
                  cancellation.cancel();
                }
              });
              try {
                await goBackendProcess.importBrowserCookie(
                  cancellation: cancellation,
                  accept: (bytes) async {
                    importing = true;
                    await browserLogin.importCookie(
                      account: BiliSailAccount.fromVerifiedMid(
                        startupPairing.platformAccountId,
                      ),
                      bytes: bytes,
                      cancellation: cancellation,
                    );
                  },
                );
              } finally {
                await subscription.cancel();
                browserImportRunning = false;
                if (session.current.isSignedIn) {
                  updateExtensionPairing(session.current);
                }
              }
            },
          );
    dependencies = AppDependencies._(
      database,
      requests,
      api,
      session,
      library,
      playback,
      playbackRepository,
      playbackRateMemory,
      playbackVolumeMemory,
      window,
      sponsorTransport,
      playbackLog,
      coreLog,
      images,
      GitHubUpdateRepository(versionLoader: loadInstalledAppVersion),
      cardPreviews,
      settings,
      downloads,
      androidDownloadStorage,
      downloadSources,
      downloadAccountSubscription,
      downloadDiagnosticSubscription,
      appRecommendationCredentials ??
          SystemCredentialStore(keyPrefix: 'bilisail.app_recommendation.v1'),
      goBackendProcess,
      extensionPairingStore,
      extensionPairingSubscription,
      browserLoginImport,
    );
    if (coreLog != null) {
      androidDownloadStorage?.startMediaScanLogging(coreLog);
    }
    return dependencies;
  }

  Widget scope(Widget child) {
    final videos = ApiVideoRepository(api, requests);
    final live = ApiLiveRepository(
      LiveClient(api),
      requests,
      accountScope: () => session.accountScope,
    );
    final feedRepository = ApiFeedRepository(
      api,
      requests,
      appIdentity: appRecommendationIdentity,
    );
    final homeRepository = ApiHomeRepository(
      HomeClient(api),
      requests,
      accountScope: () => session.accountScope,
    );
    final searchRepository = ApiSearchRepository(api, requests);
    final videoExtras = ApiVideoExtrasRepository(api, requests);
    final watchHistoryRepository = ApiLibraryRepository(
      WatchHistoryClient(api),
      requests,
      accountScope: () => session.accountScope,
    );
    final recommendationHistoryRepository = ApiLibraryRepository(
      WatchHistoryClient(api),
      requests,
      accountScope: () => session.accountScope,
      enrichHistory: false,
    );
    final profileRepository = ApiProfileRepository(
      ProfileClient(api),
      requests,
      accountScope: () => session.accountScope,
    );
    final goBackendClient = _goBackendProcess.apiClient;
    return ProviderScope(
      overrides: [
        logExportRepositoryProvider.overrideWithValue(logExports),
        bilibiliLinkRepositoryProvider.overrideWithValue(
          PublicBilibiliLinkRepository(api, requests),
        ),
        downloadRepositoryProvider.overrideWithValue(downloads),
        publicDownloadStorageProvider.overrideWithValue(
          _androidDownloadStorage,
        ),
        downloadSourceRepositoryProvider.overrideWithValue(downloadSources),
        sessionEpochProvider.overrideWithValue(() => requests.sessionEpoch),
        goBackendProcessProvider.overrideWithValue(_goBackendProcess),
        browserLoginImportProvider.overrideWithValue(_browserLoginImport),
        biliExtensionPairingStoreProvider.overrideWithValue(
          extensionPairingStore,
        ),
        verifiedBiliMidProvider.overrideWith(
          (ref) =>
              ref.watch(authControllerProvider.select((state) => state.mid)),
        ),
        biliRecommendationSessionProvider.overrideWithValue(
          _BiliRecommendationSessionPort(session, requests),
        ),
        biliSailDataAdapterFactoryProvider.overrideWithValue(
          (account) => BiliSailDataAdapter(
            account: account,
            feed: feedRepository,
            rankingRepository: feedRepository,
            searchRepository: searchRepository,
            videoExtras: videoExtras,
            library: recommendationHistoryRepository,
            favoritesRepository: homeRepository,
            followingRepository: profileRepository,
            currentSessionScope: () => session.accountScope,
          ),
        ),
        if (goBackendClient != null)
          videoSourceInteractionReporterProvider.overrideWith(
            (ref) =>
                (target, actions) => ref
                    .read(biliRecommendationControllerProvider.notifier)
                    .recordUserInteractions(
                      videoId: target.id,
                      actions: actions,
                    ),
          ),
        searchQuerySourceReporterProvider.overrideWith(
          (ref) => ref
              .read(biliRecommendationControllerProvider.notifier)
              .recordSearchQuery,
        ),
        if (goBackendClient != null)
          biliRecommendationRepositoryProvider.overrideWithValue(
            GoBiliRecommendationRepository(goBackendClient),
          ),
        castMediaRepositoryProvider.overrideWithValue(
          ApiCastMediaRepository(
            api,
            requests,
            credentials: () => session.appCredentials,
          ),
        ),
        castDeviceRepositoryFactoryProvider.overrideWithValue(
          DlnaCastRepository.new,
        ),
        castLifetimeTrackerProvider.overrideWithValue(requests.trackLifetime),
        playbackViewerRepositoryProvider.overrideWithValue(_playbackRepository),
        appUpdateRepositoryProvider.overrideWithValue(updates),
        updateCheckStoreProvider.overrideWithValue(
          SqliteUpdateCheckStore(database),
        ),
        appUpdateLinkOpenerProvider.overrideWith(
          (ref) => ref.watch(externalLinkOpenerProvider),
        ),
        accountMessageIndicatorProvider.overrideWith((ref) {
          final unread = ref.watch(unreadMessagesProvider);
          return AccountMessageIndicator(
            count: unread.isLoading || unread.hasError
                ? 0
                : unread.value?.values.fold<int>(0, (a, b) => a + b) ?? 0,
            failed: unread.hasError,
            refresh: () => ref.invalidate(unreadMessagesProvider),
          );
        }),
        accountOverviewRepositoryProvider.overrideWithValue(
          ApiAccountOverviewRepository(AccountClient(api), requests),
        ),
        messageRepositoryProvider.overrideWithValue(
          ApiMessageRepository(
            MessageClient(api),
            requests,
            accountScope: () => session.accountScope,
          ),
        ),
        messageCenterRepositoryProvider.overrideWithValue(
          ApiMessageCenterRepository(
            MessageCenterClient(api),
            requests,
            accountScope: () => session.accountScope,
          ),
        ),
        messageImagePickerProvider.overrideWithValue(({int? viewId}) async {
          final images = await pickCommentImages(1, viewId: viewId);
          if (images.isEmpty) return null;
          final image = images.first;
          return MessageLocalImage(
            bytes: image.bytes,
            mimeType: image.mimeType,
          );
        }),
        pgcRepositoryProvider.overrideWithValue(
          ApiPgcRepository(
            PgcClient(api),
            requests,
            accountScope: () => session.accountScope,
          ),
        ),
        courseRepositoryProvider.overrideWithValue(
          ApiPgcRepository(
            PgcClient(api),
            requests,
            course: true,
            accountScope: () => session.accountScope,
          ),
        ),
        pgcFollowRepositoryProvider.overrideWithValue(
          ApiPgcFollowRepository(
            PgcClient(api),
            requests,
            accountScope: () => session.accountScope,
          ),
        ),
        pgcResumeRepositoryProvider.overrideWithValue(
          LocalPgcResumeRepository(
            resumeEnabled: () async => (await settings.load()).resumePlayback,
            latestEpisode: library.latestPgcEpisode,
            latestCourseEpisode: (scope, ids) =>
                library.latestPgcEpisode(scope, ids, course: true),
          ),
        ),
        pgcDanmakuRepositoryProvider.overrideWithValue(
          ApiPgcDanmakuRepository(
            VideoActionsClient(api),
            requests,
            accountScope: () => session.accountScope,
          ),
        ),
        liveRepositoryProvider.overrideWithValue(live),
        livePreviewRepositoryProvider.overrideWithValue(live),
        liveViewerRepositoryProvider.overrideWithValue(live),
        liveChatRepositoryProvider.overrideWithValue(live),
        liveDanmakuRepositoryProvider.overrideWithValue(
          ApiLiveDanmakuRepository(
            LiveClient(api),
            requests,
            accountScope: () => session.accountScope,
          ),
        ),
        feedRepositoryProvider.overrideWithValue(feedRepository),
        appRecommendationIdentityRepositoryProvider.overrideWithValue(
          appRecommendationIdentity,
        ),
        homeRepositoryProvider.overrideWithValue(homeRepository),
        favoriteFolderRepositoryProvider.overrideWithValue(
          ApiFavoriteFolderRepository(
            FavoriteFolderClient(api),
            requests,
            accountScope: () => session.accountScope,
          ),
        ),
        searchRepositoryProvider.overrideWithValue(searchRepository),
        searchHistoryScopeProvider.overrideWith((ref) {
          ref.watch(authControllerProvider.select((state) => state.mid));
          return session.accountScope;
        }),
        searchHistoryRecordingProvider.overrideWith(
          (ref) => ref.watch(
            settingsControllerProvider.select(
              (state) => state.asData?.value.recordSearchHistory ?? false,
            ),
          ),
        ),
        searchHistoryRecordingWriterProvider.overrideWith(
          (ref) =>
              (enabled) => ref
                  .read(settingsControllerProvider.notifier)
                  .setRecordSearchHistory(enabled),
        ),
        searchDiscoveryRepositoryProvider.overrideWithValue(
          SqliteSearchDiscoveryRepository(
            database,
            SearchClient(api),
            requests,
            accountScope: () => session.accountScope,
          ),
        ),
        profileRepositoryProvider.overrideWithValue(profileRepository),
        videoActionsRepositoryProvider.overrideWithValue(
          ApiVideoActionsRepository(
            VideoActionsClient(api),
            requests,
            accountScope: () => session.accountScope,
            appCredentials: () => session.appCredentials,
          ),
        ),
        featuredPlayInfoPreparationProvider.overrideWithValue(
          _playbackRepository.featuredPlayInfo.prepare,
        ),
        videoRepositoryProvider.overrideWithValue(videos),
        interactiveVideoRepositoryProvider.overrideWithValue(videos),
        videoCardPreviewPlaybackProvider.overrideWithValue(cardPreviews),
        videoCardWatchLaterRepositoryProvider.overrideWith(
          (ref) => AppVideoCardWatchLaterRepository(
            ref.watch(homeRepositoryProvider),
            (entry, cancellation) => ref
                .read(watchLaterRemovalProvider(session.accountScope).notifier)
                .remove(entry, cancellation: cancellation),
            removedIds: () => ref
                .read(watchLaterRemovalProvider(session.accountScope))
                .removed,
          ),
        ),
        videoCardWatchLaterAddedProvider.overrideWith(
          (ref) =>
              (id) => ref
                  .read(
                    watchLaterRemovalProvider(session.accountScope).notifier,
                  )
                  .restore(id.value),
        ),
        videoCardPlaybackRepositoryProvider.overrideWithValue(
          ApiVideoPreviewRepository(
            api,
            requests,
            cdnPreference: () async => (await settings.load()).mediaCdn,
          ),
        ),
        collectionSubscriptionRepositoryProvider.overrideWithValue(
          ApiCollectionSubscriptionRepository(
            CollectionSubscriptionClient(api),
            requests,
            accountScope: () => session.accountScope,
          ),
        ),
        videoAuthorRepositoryProvider.overrideWithValue(
          ApiVideoAuthorRepository(
            VideoAuthorClient(api),
            FollowGroupClient(api),
            requests,
            accountScope: () => session.accountScope,
          ),
        ),
        videoExtrasRepositoryProvider.overrideWithValue(videoExtras),
        commentImagePickerProvider.overrideWithValue(pickCommentImages),
        videoCommentsRepositoryProvider.overrideWithValue(
          ApiCommentsRepository(
            api,
            requests,
            accountScope: () => session.accountScope,
          ),
        ),
        commentsRepositoryProvider.overrideWith(
          (ref, type) => ApiCommentsRepository(
            api,
            requests,
            type: type,
            accountScope: () => session.accountScope,
          ),
        ),
        articleRepositoryProvider.overrideWithValue(
          ApiArticleRepository(ArticleClient(api), requests),
        ),
        dynamicRepositoryProvider.overrideWithValue(
          ApiDynamicRepository(
            DynamicClient(api),
            requests,
            accountScope: () => session.accountScope,
          ),
        ),
        dynamicImagePickerProvider.overrideWithValue(
          (remaining, {int? viewId}) => pickLocalImages(
            remaining,
            viewId: viewId,
            label: '动态图片',
            maxCount: DynamicComposerState.maxImages,
          ),
        ),
        dynamicComposerRepositoryProvider.overrideWithValue(
          ApiDynamicComposerRepository(
            DynamicPublishClient(api),
            requests,
            accountScope: () => session.accountScope,
          ),
        ),
        dynamicTopicRepositoryProvider.overrideWithValue(
          ApiDynamicTopicRepository(
            DynamicTopicClient(api),
            requests,
            accountScope: () => session.accountScope,
          ),
        ),
        libraryRepositoryProvider.overrideWithValue(watchHistoryRepository),
        settingsRepositoryProvider.overrideWithValue(settings),
        appIconServiceProvider.overrideWithValue(const NativeAppIconService()),
        cdnSpeedTestRepositoryProvider.overrideWithValue(
          ApiCdnSpeedTestRepository(api, requests),
        ),
        settingsDefaultsProvider.overrideWithValue(settings.defaults),
        systemFontCatalogProvider.overrideWithValue(
          const NativeSystemFontCatalog(),
        ),
        authRepositoryProvider.overrideWithValue(session),
        originalImageRepositoryProvider.overrideWithValue(
          NetworkOriginalImageRepository(),
        ),
        if (Platform.isIOS || Platform.isLinux)
          commentImageSaverProvider.overrideWithValue(saveCommentImageFile),
        imageExportServiceProvider.overrideWithValue(
          const NativeImageExportService(),
        ),
        imageViewerSessionProvider.overrideWith(
          (ref) => ref.watch(
            authControllerProvider.select((state) => (state.status, state.mid)),
          ),
        ),
        playbackManagerProvider.overrideWithValue(playback),
      ],
      child: child,
    );
  }

  Future<void> close() => _closing ??= _close();

  Future<void> _close() async {
    coreLog?.record(CoreDiagnosticEvent.shutdown);
    updates.close();
    try {
      await _extensionPairingSubscription.cancel();
      await _goBackendProcess.close();
      await _downloadAccountSubscription.cancel();
      await _downloadDiagnosticSubscription.cancel();
      await downloads.close();
      await cardPreviews.close();
      // Flush the final history observation while its account epoch is valid.
      await playback.close();
    } finally {
      _androidDownloadStorage?.stopMediaScanLogging();
      try {
        // SDK-managed HWNDs must retire while the shared engine and its message
        // loop are still alive, after their Flutter views have unmounted.
        await playbackWindow.close();
      } finally {
        requests.advanceSession();
        try {
          try {
            await appRecommendationIdentity.close();
          } finally {
            await session.dispose();
          }
        } finally {
          try {
            sponsorTransport.close();
            api.close();
          } finally {
            try {
              try {
                await playbackVolumeMemory.flush();
              } finally {
                await database.close();
              }
            } finally {
              try {
                await playbackLog?.close();
                await coreLog?.close();
                await images.close();
              } finally {
                await window.dispose();
              }
            }
          }
        }
      }
    }
  }
}

final class _BiliRecommendationSessionPort
    implements BiliRecommendationSessionPort {
  const _BiliRecommendationSessionPort(this._session, this._requests);

  final SessionRepository _session;
  final ApiRequests _requests;

  @override
  String get accountScope => _session.accountScope;

  @override
  int get sessionEpoch => _requests.sessionEpoch;

  @override
  Stream<void> get changes => _session.changes.map((_) {});
}
