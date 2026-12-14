import '../../../bilisail_source/data_adapter.dart';
import '../../../domain/request_cancellation.dart';
import '../../../domain/video.dart';

final class BiliRecommendationItem {
  BiliRecommendationItem({
    required this.rank,
    required this.candidateId,
    required this.platformItemId,
    required this.kind,
    required this.title,
    required this.url,
    required Map<String, Object?> metadata,
    required List<String> reasonCodes,
    required this.feedback,
    this.description,
    this.expression = '',
    this.topicLabel = '',
    this.video,
  }) : metadata = Map.unmodifiable(metadata),
       reasonCodes = List.unmodifiable(reasonCodes);

  final int rank;
  final String candidateId;
  final String platformItemId;
  final String kind;
  final String title;
  final String url;
  final String? description;
  final String expression;
  final String topicLabel;
  final Map<String, Object?> metadata;
  final List<String> reasonCodes;
  final String feedback;
  final VideoSummary? video;

  BiliRecommendationItem withFeedback(String value) => BiliRecommendationItem(
    rank: rank,
    candidateId: candidateId,
    platformItemId: platformItemId,
    kind: kind,
    title: title,
    url: url,
    description: description,
    expression: expression,
    topicLabel: topicLabel,
    metadata: metadata,
    reasonCodes: reasonCodes,
    feedback: value,
    video: video,
  );
}

final class BiliRecommendationPage {
  BiliRecommendationPage({
    required this.runId,
    required Iterable<BiliRecommendationItem> items,
    this.nextCursor,
    this.semanticStatus,
    this.embeddingIndexed,
    this.embeddingTotal,
    this.modelRanked = false,
  }) : items = List.unmodifiable(items);

  final String runId;
  final List<BiliRecommendationItem> items;
  final String? nextCursor;
  final String? semanticStatus;
  final int? embeddingIndexed;
  final int? embeddingTotal;
  final bool modelRanked;
}

enum BiliLibrarySection {
  favorite('favorite'),
  watchLater('watch-later'),
  removed('removed'),
  opened('opened'),
  shown('shown'),
  dismissed('dismissed');

  const BiliLibrarySection(this.path);
  final String path;
}

final class BiliLibraryItem {
  const BiliLibraryItem({
    required this.content,
    required this.occurredAt,
    this.collection,
    this.runId,
    this.nativeAction = '',
    this.nativeStatus = '',
  });

  final BiliRecommendationItem content;
  final DateTime occurredAt;
  final BiliLibrarySection? collection;
  final String? runId;
  final String nativeAction;
  final String nativeStatus;
}

final class BiliLibraryPage {
  BiliLibraryPage(Iterable<BiliLibraryItem> items, this.nextCursor)
    : items = List.unmodifiable(items);

  final List<BiliLibraryItem> items;
  final String? nextCursor;
}

final class BiliSailBehaviorEvent {
  BiliSailBehaviorEvent({
    required this.platformEventId,
    required this.platformItemId,
    required this.occurredAtMs,
    required Map<String, Object?> metadata,
    this.candidateRegistered = true,
  }) : metadata = Map.unmodifiable(metadata);

  final String platformEventId;
  final String platformItemId;
  final int occurredAtMs;
  final Map<String, Object?> metadata;
  final bool candidateRegistered;

  Map<String, Object?> toEventInput() => {
    'platformEventId': platformEventId,
    'candidateId': candidateRegistered ? 'bilibili:$platformItemId' : '',
    'eventType': 'interaction',
    'occurredAtMs': occurredAtMs,
    'metadata': metadata,
  };
}

final class BiliRecommendationTopic {
  const BiliRecommendationTopic({
    required this.name,
    required this.polarity,
    required this.state,
    required this.evidenceCount,
    required this.manual,
  });

  final String name;
  final String polarity;
  final String state;
  final int evidenceCount;
  final bool manual;
}

final class BiliRecommendationEvidence {
  BiliRecommendationEvidence({
    required this.id,
    required this.kind,
    required List<String> topics,
    required this.atMs,
    this.sequence = 0,
    this.candidateId = '',
    this.retractedAtMs = 0,
  }) : topics = List.unmodifiable(topics);

  final String id;
  final String kind;
  final List<String> topics;
  final int atMs;
  final int sequence;
  final String candidateId;
  final int retractedAtMs;
}

final class BiliRecommendationAwareness {
  BiliRecommendationAwareness({
    required this.topic,
    required this.state,
    required List<String> evidenceIds,
  }) : evidenceIds = List.unmodifiable(evidenceIds);

  final String topic;
  final String state;
  final List<String> evidenceIds;
}

final class BiliRecommendationInsight {
  BiliRecommendationInsight({
    required this.topic,
    required this.polarity,
    required this.confidence,
    required this.verdict,
    required List<String> evidenceIds,
  }) : evidenceIds = List.unmodifiable(evidenceIds);

  final String topic;
  final String polarity;
  final double confidence;
  final String verdict;
  final List<String> evidenceIds;
}

final class BiliRecommendationProbe {
  BiliRecommendationProbe({
    required this.id,
    required this.topic,
    required this.kind,
    required this.status,
    required this.createdAtMs,
    required this.untilMs,
    required this.defers,
    List<String> evidenceIds = const [],
    List<String> basisIds = const [],
  }) : evidenceIds = List.unmodifiable(evidenceIds),
       basisIds = List.unmodifiable(basisIds);

  final String id;
  final String topic;
  final String kind;
  final String status;
  final int createdAtMs;
  final int untilMs;
  final int defers;
  final List<String> evidenceIds;
  final List<String> basisIds;
}

final class BiliRecommendationProfile {
  BiliRecommendationProfile({
    this.portrait = '',
    Iterable<String> coreTraits = const [],
    Iterable<String> deepNeeds = const [],
    Iterable<String> principles = const [],
    Iterable<String> drivers = const [],
    Iterable<BiliRecommendationTopic> interests = const [],
    Iterable<BiliRecommendationAwareness> awareness = const [],
    Iterable<BiliRecommendationInsight> insights = const [],
    Iterable<BiliRecommendationProbe> probes = const [],
    Iterable<BiliRecommendationEvidence> evidence = const [],
    Map<String, List<String>> layerEvidence = const {},
    Iterable<String> roles = const [],
    this.lifeStage = '',
    this.currentPhase = '',
    Iterable<String> cognitiveStyle = const [],
    this.preferredPace = '',
    this.context = '',
    this.preferredDuration = '',
    this.exploration = 0,
    Iterable<String> favoriteCreators = const [],
  }) : coreTraits = List.unmodifiable(coreTraits),
       deepNeeds = List.unmodifiable(deepNeeds),
       principles = List.unmodifiable(principles),
       drivers = List.unmodifiable(drivers),
       interests = List.unmodifiable(interests),
       awareness = List.unmodifiable(awareness),
       insights = List.unmodifiable(insights),
       probes = List.unmodifiable(probes),
       evidence = List.unmodifiable(evidence),
       layerEvidence = Map.unmodifiable({
         for (final entry in layerEvidence.entries)
           entry.key: List<String>.unmodifiable(entry.value),
       }),
       roles = List.unmodifiable(roles),
       cognitiveStyle = List.unmodifiable(cognitiveStyle),
       favoriteCreators = List.unmodifiable(favoriteCreators);

  final String portrait;
  final List<String> coreTraits;
  final List<String> deepNeeds;
  final List<String> principles;
  final List<String> drivers;
  final List<BiliRecommendationTopic> interests;
  final List<BiliRecommendationAwareness> awareness;
  final List<BiliRecommendationInsight> insights;
  final List<BiliRecommendationProbe> probes;
  final List<BiliRecommendationEvidence> evidence;
  final Map<String, List<String>> layerEvidence;
  final List<String> roles;
  final String lifeStage;
  final String currentPhase;
  final List<String> cognitiveStyle;
  final String preferredPace;
  final String context;
  final String preferredDuration;
  final double exploration;
  final List<String> favoriteCreators;
}

final class BiliDiscoveryHints {
  const BiliDiscoveryHints({
    this.keywords = const [],
    this.explore = const [],
    this.relatedCandidateIds = const [],
    this.useRanking = false,
    this.poolAvailable = 0,
  });

  final List<String> keywords;
  final List<String> explore;
  final List<String> relatedCandidateIds;
  final bool useRanking;
  final int poolAvailable;
}

abstract interface class BiliRecommendationRepository {
  Future<void> ensureAccount({
    required BiliSailAccount account,
    required RequestCancellation cancellation,
  });

  Future<void> ingestCandidates({
    required BiliSailAccount account,
    required List<BiliSailSourceCandidate> candidates,
    required RequestCancellation cancellation,
  });

  Future<void> recordSourceEvents({
    required BiliSailAccount account,
    required List<BiliSailBehaviorEvent> events,
    required RequestCancellation cancellation,
  });

  Future<BiliDiscoveryHints> loadDiscoveryHints({
    required BiliSailAccount account,
    required RequestCancellation cancellation,
  });

  Future<BiliRecommendationPage> createRun({
    required BiliSailAccount account,
    required List<BiliSailSourceCandidate> candidates,
    required RequestCancellation cancellation,
    bool surprise = false,
  });

  Future<BiliRecommendationPage> loadMore({
    required BiliSailAccount account,
    required String runId,
    required String cursor,
    required RequestCancellation cancellation,
  });

  Future<void> recordImpressions({
    required BiliSailAccount account,
    required String runId,
    required List<int> ranks,
    required RequestCancellation cancellation,
  });

  Future<void> recordOpen({
    required BiliSailAccount account,
    required String runId,
    required int rank,
    required RequestCancellation cancellation,
  });

  Future<BiliLibraryPage> loadLibrary({
    required BiliSailAccount account,
    required BiliLibrarySection section,
    required RequestCancellation cancellation,
    String? before,
  });

  Future<BiliLibraryItem> changeSaved({
    required BiliSailAccount account,
    required BiliLibrarySection collection,
    required String candidateId,
    required bool remove,
    required RequestCancellation cancellation,
  });

  Future<BiliLibraryItem> recordNativeSave({
    required BiliSailAccount account,
    required BiliLibrarySection collection,
    required String candidateId,
    required bool remove,
    required String status,
    required RequestCancellation cancellation,
  });

  /// An empty kind withdraws the current feedback for this rank.
  Future<void> submitFeedback({
    required BiliSailAccount account,
    required String runId,
    required int rank,
    required String kind,
    required RequestCancellation cancellation,
  });

  Future<BiliRecommendationProfile> loadProfile({
    required BiliSailAccount account,
    required RequestCancellation cancellation,
  });

  Future<BiliRecommendationProfile> correctTopic({
    required BiliSailAccount account,
    required String topic,
    required String polarity,
    required RequestCancellation cancellation,
  });

  Future<BiliRecommendationProfile> rebuildProfile({
    required BiliSailAccount account,
    required RequestCancellation cancellation,
    bool model = false,
  });

  Future<BiliRecommendationProfile> generateProbes({
    required BiliSailAccount account,
    required RequestCancellation cancellation,
    bool model = false,
  });

  Future<BiliRecommendationProfile> actOnProbe({
    required BiliSailAccount account,
    required String probeId,
    required String action,
    required RequestCancellation cancellation,
  });
}
