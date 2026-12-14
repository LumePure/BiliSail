enum BiliAiRole { chat, embedding }

enum BiliAiDirectorMode { off, shadow, enforce }

final class BiliAiDirectorConfiguration {
  const BiliAiDirectorConfiguration({
    this.mode = BiliAiDirectorMode.off,
    this.strategy = 'agent_jev',
  });

  final BiliAiDirectorMode mode;
  final String strategy;
}

final class BiliAiRoleConfiguration {
  const BiliAiRoleConfiguration({
    required this.configured,
    required this.baseUrl,
    required this.model,
    required this.keyConfigured,
    this.dimensions,
  });

  final bool configured;
  final String baseUrl;
  final String model;
  final bool keyConfigured;
  final int? dimensions;
}

final class BiliAiConfiguration {
  const BiliAiConfiguration({
    required this.chat,
    required this.embedding,
    this.director = const BiliAiDirectorConfiguration(),
  });

  final BiliAiRoleConfiguration chat;
  final BiliAiRoleConfiguration embedding;
  final BiliAiDirectorConfiguration director;
}

final class BiliAiRoleStatus {
  const BiliAiRoleStatus({
    required this.configured,
    required this.model,
    this.errorCode,
  });

  final bool configured;
  final String model;
  final String? errorCode;
}

final class BiliAiStatus {
  const BiliAiStatus({required this.chat, required this.embedding});

  final BiliAiRoleStatus chat;
  final BiliAiRoleStatus embedding;
}

final class BiliAiSettingsSnapshot {
  const BiliAiSettingsSnapshot({
    required this.configuration,
    required this.status,
  });

  final BiliAiConfiguration configuration;
  final BiliAiStatus status;
}

final class BiliAiRoleDraft {
  const BiliAiRoleDraft({
    required this.baseUrl,
    required this.model,
    this.dimensions,
  });

  final String baseUrl;
  final String model;
  final int? dimensions;
}

/// Keys are accepted only when saving/testing; never expose them in snapshots.
final class BiliAiConfigurationDraft {
  const BiliAiConfigurationDraft({
    required this.chat,
    required this.embedding,
    this.director,
    this.chatApiKey,
    this.embeddingApiKey,
    this.clearChatApiKey = false,
    this.clearEmbeddingApiKey = false,
  });

  final BiliAiRoleDraft chat;
  final BiliAiRoleDraft embedding;
  final BiliAiDirectorConfiguration? director;
  final String? chatApiKey;
  final String? embeddingApiKey;
  final bool clearChatApiKey;
  final bool clearEmbeddingApiKey;

  @override
  String toString() => 'BiliAiConfigurationDraft(<credentials redacted>)';
}

final class BiliAiConnectionTestResult {
  const BiliAiConnectionTestResult({
    required this.model,
    required this.latencyMs,
  });

  final String model;
  final int latencyMs;
}

abstract interface class BiliAiConfigurationRepository {
  Future<BiliAiSettingsSnapshot> initialize();
  Future<BiliAiSettingsSnapshot> refresh();
  Future<BiliAiSettingsSnapshot> saveConfiguration(
    BiliAiConfigurationDraft draft,
  );
  Future<BiliAiConnectionTestResult> testRole(
    BiliAiRole role,
    BiliAiRoleDraft draft, {
    String? apiKey,
  });
}
