import 'dart:convert';

import 'package:bilisail/bilisail_source/source_event.dart';
import 'package:bilisail/domain/recommendation_card.dart';
import 'package:bilisail/domain/recommendation_source.dart';
import 'package:bilisail/domain/video.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('Source API events keep the existing recommendation action without tracking identifiers', () {
    const RecommendationEvent event = (
      card: RecommendationCard(
        source: RecommendationSource.web,
        epoch: 1,
        id: '42',
        goto: 'av',
        trackId: 'private-attribution',
      ),
      interaction: RecommendationInteraction.click,
      timestamp: 1730000000123,
      position: 4,
      row: 2,
      column: 1,
    );
    final input = recommendationSourceEvent(
      event: event,
      eventId: 'event-42',
      videoId: const VideoId('BV1AbCdEfGhJ'),
    );
    expect(input['platformEventId'], 'event-42');
    expect(input['eventType'], 'interaction');
    expect(input['occurredAtMs'], 1730000000123);
    expect(input['metadata'], containsPair('action', 'click'));
    expect(jsonEncode(input), isNot(contains('private-attribution')));
  });
}
