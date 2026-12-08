import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../domain/bili_ai_settings.dart';

final biliAiConfigurationRepositoryProvider =
    Provider<BiliAiConfigurationRepository?>((ref) => null);

final biliAiSettingsControllerProvider =
    AsyncNotifierProvider<BiliAiSettingsController, BiliAiSettingsSnapshot>(
      BiliAiSettingsController.new,
    );

final class BiliAiSettingsController
    extends AsyncNotifier<BiliAiSettingsSnapshot> {
  @override
  Future<BiliAiSettingsSnapshot> build() async {
    final repository = ref.watch(biliAiConfigurationRepositoryProvider);
    if (repository == null) {
      return _unavailableSnapshot();
    }
    return repository.initialize();
  }

  Future<BiliAiSettingsSnapshot> refresh() =>
      _run((repository) => repository.refresh());

  Future<BiliAiSettingsSnapshot> save(BiliAiConfigurationDraft draft) =>
      _run((repository) => repository.saveConfiguration(draft));

  Future<BiliAiConnectionTestResult> testRole(
    BiliAiRole role,
    BiliAiRoleDraft draft, {
    String? apiKey,
  }) {
    final repository = ref.read(biliAiConfigurationRepositoryProvider);
    if (repository == null) {
      throw const BiliAiFeatureUnavailable();
    }
    return repository.testRole(role, draft, apiKey: apiKey);
  }

  Future<BiliAiSettingsSnapshot> _run(
    Future<BiliAiSettingsSnapshot> Function(
      BiliAiConfigurationRepository repository,
    )
    action,
  ) async {
    final repository = ref.read(biliAiConfigurationRepositoryProvider);
    if (repository == null) {
      const unavailable = BiliAiFeatureUnavailable();
      state = AsyncError(unavailable, StackTrace.current);
      throw unavailable;
    }
    final previous = state;
    if (!previous.hasValue) state = const AsyncLoading();
    try {
      final snapshot = await action(repository);
      if (ref.mounted) state = AsyncData(snapshot);
      return snapshot;
    } on Object catch (error, stack) {
      if (ref.mounted) {
        state = previous.hasValue ? previous : AsyncError(error, stack);
      }
      Error.throwWithStackTrace(error, stack);
    }
  }
}

BiliAiSettingsSnapshot _unavailableSnapshot() => const BiliAiSettingsSnapshot(
  configuration: BiliAiConfiguration(
    chat: BiliAiRoleConfiguration(
      configured: false,
      baseUrl: '',
      model: '',
      keyConfigured: false,
    ),
    embedding: BiliAiRoleConfiguration(
      configured: false,
      baseUrl: '',
      model: '',
      keyConfigured: false,
    ),
  ),
  status: BiliAiStatus(
    chat: BiliAiRoleStatus(configured: false, model: ''),
    embedding: BiliAiRoleStatus(configured: false, model: ''),
  ),
);

final class BiliAiFeatureUnavailable implements Exception {
  const BiliAiFeatureUnavailable();

  @override
  String toString() => '本机 AI 服务尚未启动';
}
