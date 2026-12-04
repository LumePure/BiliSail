import '../domain/recommendation_card.dart';
import '../domain/video.dart';

/// Map an existing recommendation event for the local source service. This
/// does not send or repeat any Bilibili action, and keeps site attribution
/// identifiers inside BiliSail's own reporting flow.
Map<String, Object?> recommendationSourceEvent({
  required RecommendationEvent event,
  required String eventId,
  required VideoId videoId,
}) => _interaction(
  eventId: eventId,
  occurredAtMs: event.timestamp,
  videoId: videoId,
  action: event.interaction.name,
  details: {
    'position': event.position,
    'row': event.row,
    'column': event.column,
  },
);

/// Record a confirmed UI action, using the same producer ID on delivery retry.
/// Calling this mapper never performs the original Bilibili action.
Map<String, Object?> confirmedSourceInteraction({
  required String eventId,
  required DateTime occurredAt,
  required VideoId videoId,
  required String action,
  Duration? position,
}) => _interaction(
  eventId: eventId,
  occurredAtMs: occurredAt.millisecondsSinceEpoch,
  videoId: videoId,
  action: action,
  details: {if (position != null) 'positionMs': position.inMilliseconds},
);

Map<String, Object?> _interaction({
  required String eventId,
  required int occurredAtMs,
  required VideoId videoId,
  required String action,
  required Map<String, int> details,
}) {
  if (!RegExp(r'^[A-Za-z0-9._:-]{1,128}$').hasMatch(eventId) ||
      !RegExp(r'^[a-z0-9._-]{1,64}$').hasMatch(action) ||
      occurredAtMs <= 0 ||
      !videoId.isValid) {
    throw ArgumentError('Invalid Bilibili event identity, action, or time.');
  }
  return {
    'platformEventId': eventId,
    'eventType': 'interaction',
    'occurredAtMs': occurredAtMs,
    'metadata': {'platformItemId': videoId.value, 'action': action, ...details},
  };
}
