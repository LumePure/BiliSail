import '../../../bilisail_source/data_adapter.dart';
import '../../../domain/request_cancellation.dart';

final class BiliAiEmbeddingIndexStatus {
  const BiliAiEmbeddingIndexStatus({
    required this.jobId,
    required this.state,
    required this.indexed,
    required this.total,
    required this.pending,
    required this.processed,
    required this.failed,
    required this.startedAtMs,
    required this.updatedAtMs,
    required this.model,
  });

  final String jobId;
  final String state;
  final int indexed;
  final int total;
  final int pending;
  final int processed;
  final int failed;
  final int startedAtMs;
  final int updatedAtMs;
  final String model;

  bool get isRunning =>
      state == 'queued' || state == 'running' || state == 'indexing';
  bool get isComplete => state == 'completed' && pending == 0;
}

final class BiliSemanticCandidate {
  BiliSemanticCandidate({
    required this.candidateId,
    required this.platformItemId,
    required this.kind,
    required this.title,
    required this.url,
    required this.rank,
    required this.similarity,
    required Map<String, Object?> metadata,
    this.description,
  }) : metadata = Map.unmodifiable(metadata);

  final String candidateId;
  final String platformItemId;
  final String kind;
  final String title;
  final String url;
  final String? description;
  final int rank;
  final double similarity;
  final Map<String, Object?> metadata;
}

final class BiliSemanticSearchResponse {
  BiliSemanticSearchResponse({
    Iterable<BiliSemanticCandidate> items = const [],
    this.indexing,
  }) : items = List.unmodifiable(items);

  final List<BiliSemanticCandidate> items;
  final BiliAiEmbeddingIndexStatus? indexing;
}

abstract interface class BiliSemanticSearchRepository {
  Future<BiliSemanticSearchResponse> semanticSearch({
    required BiliSailAccount account,
    required String query,
    int limit = 20,
    RequestCancellation? cancellation,
  });

  Future<BiliAiEmbeddingIndexStatus> startReindex({
    required BiliSailAccount account,
    RequestCancellation? cancellation,
  });

  Future<BiliAiEmbeddingIndexStatus> readReindexStatus({
    required BiliSailAccount account,
    RequestCancellation? cancellation,
  });
}

final class BiliAiChatRelatedItem {
  const BiliAiChatRelatedItem({
    required this.candidateId,
    required this.title,
    required this.url,
    required this.similarity,
  });

  final String candidateId;
  final String title;
  final String url;
  final double similarity;
}

final class BiliAiChatMessage {
  BiliAiChatMessage({
    required this.id,
    required this.role,
    required this.content,
    required this.createdAtMs,
    Iterable<BiliAiChatRelatedItem> relatedItems = const [],
  }) : relatedItems = List.unmodifiable(relatedItems);

  final String id;
  final String role;
  final String content;
  final int createdAtMs;
  final List<BiliAiChatRelatedItem> relatedItems;
}

final class BiliAiChatConversation {
  const BiliAiChatConversation({
    required this.id,
    required this.createdAtMs,
    required this.updatedAtMs,
    required this.lastMessage,
  });

  final String id;
  final int createdAtMs;
  final int updatedAtMs;
  final String lastMessage;
}

final class BiliAiChatHistoryPage<T> {
  BiliAiChatHistoryPage(Iterable<T> items, this.nextCursor)
    : items = List.unmodifiable(items);

  final List<T> items;
  final String? nextCursor;
}

enum BiliAiChatStreamKind {
  start,
  related,
  delta,
  done,
  replay,
  error,
  cancelled,
}

final class BiliAiChatStreamUpdate {
  BiliAiChatStreamUpdate({
    required this.kind,
    required this.eventId,
    this.conversationId,
    this.messageId,
    this.requestId,
    this.text,
    this.message,
    Iterable<BiliAiChatRelatedItem> relatedItems = const [],
    this.errorCode,
    this.errorMessage,
  }) : relatedItems = List.unmodifiable(relatedItems);

  final BiliAiChatStreamKind kind;
  final String eventId;
  final String? conversationId;
  final String? messageId;
  final String? requestId;
  final String? text;
  final BiliAiChatMessage? message;
  final List<BiliAiChatRelatedItem> relatedItems;
  final String? errorCode;
  final String? errorMessage;
}

abstract interface class BiliAiChatRepository {
  Future<BiliAiChatHistoryPage<BiliAiChatConversation>> conversations({
    required BiliSailAccount account,
    String? before,
    int limit = 20,
    RequestCancellation? cancellation,
  });

  Future<BiliAiChatHistoryPage<BiliAiChatMessage>> messages({
    required BiliSailAccount account,
    required String conversationId,
    String? before,
    int limit = 40,
    RequestCancellation? cancellation,
  });

  Stream<BiliAiChatStreamUpdate> streamTurn({
    required BiliSailAccount account,
    required String requestId,
    required String message,
    String? conversationId,
    String? lastEventId,
    RequestCancellation? cancellation,
  });

  Future<void> cancelTurn({
    required BiliSailAccount account,
    required String requestId,
    RequestCancellation? cancellation,
  });

  Future<void> deleteConversation({
    required BiliSailAccount account,
    required String conversationId,
    RequestCancellation? cancellation,
  });
}
