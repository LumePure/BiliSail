import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../domain/bili_ai.dart';

final biliSemanticSearchRepositoryProvider =
    Provider<BiliSemanticSearchRepository?>((ref) => null);

final biliAiChatRepositoryProvider = Provider<BiliAiChatRepository?>(
  (ref) => null,
);
