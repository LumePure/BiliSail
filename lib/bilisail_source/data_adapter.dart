import '../domain/article_address.dart';
import '../domain/course_address.dart';
import '../domain/request_cancellation.dart';
import '../domain/video.dart';
import '../domain/user.dart';
import '../features/feed/domain/feed_repository.dart';
import '../features/feed/domain/home_channel.dart';
import '../features/feed/domain/home_repository.dart';
import '../features/library/domain/library_repository.dart';
import '../features/profile/domain/profile_repository.dart';
import '../features/search/domain/search_repository.dart';
import '../features/search/domain/search_result.dart';
import '../features/video/domain/video_extras_repository.dart';

const bilisailSourceId = 'bilibili';
const bilisailSourceVersion = '1.0.0';

final class BiliSailAccount {
  const BiliSailAccount._(this.platformAccountId);

  /// Use the MID already validated by BiliSail's SessionRepository/nav flow.
  factory BiliSailAccount.fromVerifiedMid(String mid) {
    final value = mid.trim();
    if (!RegExp(r'^[0-9]{1,20}$').hasMatch(value)) {
      throw const BiliSailSourceFailure(
        'invalid_account_id',
        'Bilibili account identity must be a verified decimal MID.',
      );
    }
    final canonical = value.replaceFirst(RegExp(r'^0+(?=[0-9])'), '');
    if (canonical == '0' ||
        (canonical.length == 20 &&
            canonical.compareTo('18446744073709551615') > 0)) {
      throw const BiliSailSourceFailure(
        'invalid_account_id',
        'Bilibili account identity must be a verified decimal MID.',
      );
    }
    return BiliSailAccount._(canonical);
  }

  final String platformAccountId;
  String get accountId => 'bilibili-$platformAccountId';
  String get scope => 'user:$platformAccountId';
}

final class BiliSailSourceFailure implements Exception {
  const BiliSailSourceFailure(this.code, this.message);

  final String code;
  final String message;

  @override
  String toString() => '$code: $message';
}

final class BiliSailSourceCandidate {
  BiliSailSourceCandidate._({
    required this.platformItemId,
    required this.kind,
    required this.url,
    required this.title,
    this.visibility = 'public',
    this.description,
    this.publishedAtMs,
    this.favoritedAtMs,
    Map<String, Object?> metadata = const {},
  }) : metadata = Map.unmodifiable(metadata);

  final String platformItemId;
  final String kind;
  final String url;
  final String title;
  final String visibility;
  final String? description;
  final int? publishedAtMs;
  final int? favoritedAtMs;
  final Map<String, Object?> metadata;

  BiliSailSourceCandidate withDiscoveryStrategy(String strategy) =>
      BiliSailSourceCandidate._(
        platformItemId: platformItemId,
        kind: kind,
        url: url,
        title: title,
        visibility: visibility,
        description: description,
        publishedAtMs: publishedAtMs,
        favoritedAtMs: favoritedAtMs,
        metadata: {...metadata, 'discoveryStrategy': strategy},
      );

  Map<String, Object?> toCandidateInput() => {
    'platformItemId': platformItemId,
    'kind': kind,
    'visibility': visibility,
    'url': url,
    'title': title,
    'description': ?description,
    'publishedAtMs': ?publishedAtMs,
    'metadata': metadata,
  };
}

final class BiliSailSourcePage {
  BiliSailSourcePage({
    required this.accountId,
    required List<BiliSailSourceCandidate> items,
    required this.hasMore,
    this.nextCursor,
  }) : items = List.unmodifiable(items);

  final String accountId;
  final List<BiliSailSourceCandidate> items;
  final bool hasMore;
  final String? nextCursor;
}

/// Read adapter over BiliSail's existing Bilibili repositories.
///
/// Account login and CredentialStore ownership stay in the auth feature. Feed,
/// search, ranking, history, favorites and following calls are delegated to the
/// same repository implementations used by the UI, so protocol/auth/cancel
/// semantics are not duplicated here. Existing playback and social-action
/// repositories remain the only owners of those contracts.
final class BiliSailDataAdapter {
  BiliSailDataAdapter({
    required this.account,
    this.feed,
    this.rankingRepository,
    this.searchRepository,
    this.videoExtras,
    this.library,
    this.favoritesRepository,
    this.followingRepository,
    required this.currentSessionScope,
  });

  final BiliSailAccount account;
  final FeedRepository? feed;
  final RankingFeedRepository? rankingRepository;
  final SearchRepository? searchRepository;
  final VideoExtrasRepository? videoExtras;
  final LibraryRepository? library;
  final HomeRepository? favoritesRepository;
  final ProfileFollowingManagementRepository? followingRepository;
  final String Function() currentSessionScope;

  Future<BiliSailSourcePage> home({
    int page = 1,
    String? categoryId,
    required RequestCancellation cancellation,
  }) async {
    final repository = _require(feed, 'home.read');
    _checkScope(cancellation);
    final result = await repository.loadFeed(
      page: page,
      categoryId: categoryId,
      cancellation: cancellation,
    );
    _checkScope(cancellation);
    return BiliSailSourcePage(
      accountId: account.accountId,
      items: result.items.map(_videoCandidate).toList(growable: false),
      hasMore: result.hasMore,
      nextCursor: result.nextCursor,
    );
  }

  Future<BiliSailSourcePage> popular({
    int page = 1,
    required RequestCancellation cancellation,
  }) async {
    final repository = _require(feed, 'home.read');
    _checkScope(cancellation);
    final result = await repository.loadPopular(
      page: page,
      cancellation: cancellation,
    );
    _checkScope(cancellation);
    return BiliSailSourcePage(
      accountId: account.accountId,
      items: result.items.map(_videoCandidate).toList(growable: false),
      hasMore: result.hasMore,
      nextCursor: result.nextCursor,
    );
  }

  Future<BiliSailSourcePage> search({
    required String query,
    int page = 1,
    SearchCategory category = SearchCategory.video,
    SearchOrder order = SearchOrder.relevance,
    SearchDuration duration = SearchDuration.any,
    SearchUserType userType = SearchUserType.any,
    SearchVideoZone videoZone = SearchVideoZone.any,
    SearchArticleZone articleZone = SearchArticleZone.any,
    SearchPublicationRange? publicationRange,
    required RequestCancellation cancellation,
  }) async {
    final repository = _require(searchRepository, 'search.read');
    final normalizedQuery = query.trim();
    if (normalizedQuery.isEmpty || page < 1) {
      throw const BiliSailSourceFailure(
        'invalid_search',
        'Search requires a query and a positive page number.',
      );
    }
    _checkScope(cancellation);
    final result = await repository.search(
      query: normalizedQuery,
      page: page,
      category: category,
      order: order,
      duration: duration,
      userType: userType,
      videoZone: videoZone,
      articleZone: articleZone,
      publicationRange: publicationRange,
      cancellation: cancellation,
    );
    _checkScope(cancellation);
    return BiliSailSourcePage(
      accountId: account.accountId,
      items: result.items.map(_searchCandidate).toList(growable: false),
      hasMore: result.hasMore,
      nextCursor: result.hasMore ? '${page + 1}' : null,
    );
  }

  Future<BiliSailSourcePage> ranking({
    String categoryId = '0',
    required RequestCancellation cancellation,
  }) async {
    final repository = _require(rankingRepository, 'ranking.read');
    _checkScope(cancellation);
    final result = await repository.loadRanking(
      categoryId: categoryId,
      cancellation: cancellation,
    );
    _checkScope(cancellation);
    return BiliSailSourcePage(
      accountId: account.accountId,
      items: result.items.map(_videoCandidate).toList(growable: false),
      hasMore: result.hasMore,
      nextCursor: result.nextCursor,
    );
  }

  Future<BiliSailSourcePage> related({
    required VideoId video,
    required RequestCancellation cancellation,
  }) async {
    final repository = _require(videoExtras, 'related.read');
    _checkScope(cancellation);
    final result = await repository.loadRelated(
      video,
      cancellation: cancellation,
    );
    _checkScope(cancellation);
    return BiliSailSourcePage(
      accountId: account.accountId,
      items: result.map(_videoCandidate).toList(growable: false),
      hasMore: false,
    );
  }

  Future<BiliSailSourcePage> history({
    HistoryCategory category = HistoryCategory.all,
    String keyword = '',
    String? cursor,
    required RequestCancellation cancellation,
  }) async {
    final repository = _require(library, 'history.read');
    _checkRepositoryScope(repository.accountScope, cancellation);
    final result = await repository.loadHistory(
      category: category,
      keyword: keyword,
      cursor: cursor,
      cancellation: cancellation,
    );
    _checkRepositoryScope(repository.accountScope, cancellation);
    return BiliSailSourcePage(
      accountId: account.accountId,
      items: result.items.map(_historyCandidate).toList(growable: false),
      hasMore: result.hasMore,
      nextCursor: result.nextCursor,
    );
  }

  Stream<BiliSailSourcePage> historyPages({
    required RequestCancellation cancellation,
  }) async* {
    final cursors = <String>{};
    String? cursor;
    while (true) {
      final result = await history(cursor: cursor, cancellation: cancellation);
      cursor = result.nextCursor;
      if (result.hasMore &&
          (cursor == null || cursor.isEmpty || !cursors.add(cursor))) {
        throw const BiliSailSourceFailure(
          'history_cursor_stalled',
          'B 站历史分页未前进，无法继续读取。',
        );
      }
      yield result;
      if (!result.hasMore) return;
    }
  }

  Future<BiliSailSourcePage> favorites({
    String? folderId,
    String section = '默认收藏夹',
    int page = 1,
    String? cursor,
    required RequestCancellation cancellation,
  }) async {
    final result = await _loadFavorites(
      section,
      folderId: folderId,
      page: page,
      cursor: cursor,
      cancellation: cancellation,
    );
    return _favoritePage(result);
  }

  Stream<BiliSailSourcePage> favoritePages({
    required RequestCancellation cancellation,
  }) async* {
    const createdFolders = '我创建的收藏夹';
    yield* _homeFavoritePages(
      '默认收藏夹',
      cancellation: cancellation,
    ).map(_favoritePage);

    final synced = <String>{};
    await for (final list in _homeFavoritePages(
      createdFolders,
      cancellation: cancellation,
    )) {
      for (final folder in list.items) {
        if (folder.kind != HomeEntryKind.folder || !synced.add(folder.id)) {
          continue;
        }
        yield* _homeFavoritePages(
          createdFolders,
          folderId: folder.id,
          cancellation: cancellation,
        ).map(_favoritePage);
      }
    }
  }

  BiliSailSourcePage _favoritePage(HomePage result) => BiliSailSourcePage(
    accountId: account.accountId,
    items: [for (final item in result.items) ?_favoriteCandidate(item)],
    hasMore: result.hasMore,
    nextCursor: result.nextCursor,
  );

  Stream<HomePage> _homeFavoritePages(
    String section, {
    String? folderId,
    required RequestCancellation cancellation,
  }) async* {
    final seen = <String>{};
    String? cursor;
    for (var page = 1; ; page++) {
      final result = await _loadFavorites(
        section,
        folderId: folderId,
        page: page,
        cursor: cursor,
        cancellation: cancellation,
      );
      _checkPageProgress(
        seen,
        result.items.map((item) => '${item.kind.name}:${item.id}'),
        hasMore: result.hasMore,
        source: '收藏',
      );
      yield result;
      if (!result.hasMore) return;
      cursor = result.nextCursor;
    }
  }

  Future<HomePage> _loadFavorites(
    String section, {
    String? folderId,
    required int page,
    String? cursor,
    required RequestCancellation cancellation,
  }) async {
    final repository = _require(favoritesRepository, 'favorites.read');
    _checkRepositoryScope(repository.accountScope, cancellation);
    final result = await repository.load(
      (
        channel: HomeChannel.favorites,
        section: section,
        scope: account.scope,
        folderId: folderId,
      ),
      page: page,
      cursor: cursor,
      cancellation: cancellation,
    );
    _checkRepositoryScope(repository.accountScope, cancellation);
    return result;
  }

  Stream<BiliSailSourcePage> followingPages({
    required RequestCancellation cancellation,
  }) async* {
    final seen = <String>{};
    for (var page = 1; ; page++) {
      final result = await following(page: page, cancellation: cancellation);
      _checkPageProgress(
        seen,
        result.items.map((item) => item.platformItemId),
        hasMore: result.hasMore,
        source: '关注',
      );
      yield result;
      if (!result.hasMore) return;
    }
  }

  void _checkPageProgress(
    Set<String> seen,
    Iterable<String> ids, {
    required bool hasMore,
    required String source,
  }) {
    final previousCount = seen.length;
    seen.addAll(ids);
    if (hasMore && seen.length == previousCount) {
      throw BiliSailSourceFailure(
        'source_page_stalled',
        'B 站$source分页未返回新条目，无法继续读取。',
      );
    }
  }

  Future<BiliSailSourcePage> following({
    int page = 1,
    required RequestCancellation cancellation,
  }) async {
    final repository = _require(followingRepository, 'following.read');
    _checkScope(cancellation);
    final result = await repository.loadManagedFollowing(
      UserId(account.platformAccountId),
      page: page,
      cancellation: cancellation,
    );
    _checkScope(cancellation);
    return BiliSailSourcePage(
      accountId: account.accountId,
      items: [
        for (final item in result.items)
          _candidate(
            platformItemId: 'mid${item.id}',
            kind: 'creator',
            url: 'https://space.bilibili.com/${item.id}',
            title: item.title,
            description: item.subtitle,
            coverUrl: item.coverUrl?.toString(),
            metadata: {
              'followedAtMs': ?item.followedAt?.millisecondsSinceEpoch,
            },
          ),
      ],
      hasMore: result.hasMore,
      nextCursor: result.hasMore ? '${page + 1}' : null,
    );
  }

  void _checkRepositoryScope(
    String repositoryScope,
    RequestCancellation cancellation,
  ) {
    _checkScope(cancellation);
    if (repositoryScope != account.scope) {
      throw const BiliSailSourceFailure(
        'account_scope_mismatch',
        'The Bilibili repository is bound to a different account.',
      );
    }
  }

  void _checkScope(RequestCancellation cancellation) {
    if (cancellation.isCancelled) {
      throw const BiliSailSourceFailure(
        'cancelled',
        'The request was cancelled.',
      );
    }
    if (currentSessionScope() != account.scope) {
      throw const BiliSailSourceFailure(
        'account_scope_mismatch',
        'The active BiliSail session no longer matches this Bilibili account.',
      );
    }
  }

  T _require<T>(T? repository, String operation) {
    if (repository == null) {
      throw BiliSailSourceFailure(
        'unsupported_capability',
        'The BiliSail adapter was not configured for $operation.',
      );
    }
    return repository;
  }
}

BiliSailSourceCandidate _videoCandidate(VideoSummary video) {
  final id = video.id.value;
  if (!video.id.isValid) {
    throw const BiliSailSourceFailure(
      'invalid_candidate',
      'A video result does not contain a valid Bilibili BV ID.',
    );
  }
  return _candidate(
    platformItemId: id,
    kind: 'video',
    url: 'https://www.bilibili.com/video/$id',
    title: video.title,
    publishedAt: video.publishedAt,
    coverUrl: video.coverUrl,
    metadata: {
      'authorName': video.author,
      'authorMid': ?video.authorId?.value,
      'durationMs': video.duration.inMilliseconds,
      'playCount': ?video.playCount,
      'likeCount': ?video.likeCount,
      'danmakuCount': ?video.danmakuCount,
      'categoryName': ?video.categoryName,
      'isFollowed': ?video.isFollowed,
      'cid': ?video.previewCid,
      'cover43Url': ?_safeCoverUrl(video.cover43Url?.toString()),
    },
  );
}

BiliSailSourceCandidate _searchCandidate(SearchEntry entry) => switch (entry) {
  SearchVideoEntry(:final video) => _videoCandidate(video),
  SearchUserEntry(:final id, :final name, :final signature, :final fans) =>
    _candidate(
      platformItemId: 'mid${id.value}',
      kind: 'creator',
      url: 'https://space.bilibili.com/${id.value}',
      title: name,
      description: signature,
      metadata: {'followerCount': ?fans},
    ),
  SearchMediaEntry(
    :final id,
    :final title,
    :final description,
    :final styles,
    :final coverUrl,
  ) =>
    _candidate(
      platformItemId: 'ss${id.value}',
      kind: 'bangumi',
      url: 'https://www.bilibili.com/bangumi/play/ss${id.value}',
      title: title,
      description: description,
      coverUrl: coverUrl?.toString(),
      metadata: {'styles': styles},
    ),
  SearchLiveEntry(
    :final id,
    :final title,
    :final author,
    :final authorId,
    :final online,
    :final area,
  ) =>
    _candidate(
      platformItemId: 'live${id.value}',
      kind: 'live',
      url: 'https://live.bilibili.com/${id.value}',
      title: title,
      metadata: {
        'authorName': author,
        'authorMid': ?authorId?.value,
        'online': ?online,
        if (area.isNotEmpty) 'area': area,
      },
    ),
  SearchArticleEntry(
    :final title,
    :final author,
    :final description,
    :final authorId,
    :final publishedAt,
    :final readAddress,
    :final coverUrl,
    :final views,
    :final likes,
    :final replies,
  ) =>
    _candidate(
      platformItemId:
          '${readAddress.kind == ArticleKind.column ? 'cv' : 'opus'}${readAddress.id}',
      kind: 'article',
      url: readAddress.webUri.toString(),
      title: title,
      description: description,
      publishedAt: publishedAt,
      coverUrl: coverUrl?.toString(),
      metadata: {
        'authorName': author,
        'authorMid': ?authorId?.value,
        'viewCount': ?views,
        'likeCount': ?likes,
        'replyCount': ?replies,
      },
    ),
};

BiliSailSourceCandidate _historyCandidate(WatchHistoryEntry entry) {
  if (entry.episodeId case final episodeId?) {
    if (!RegExp(r'^[1-9][0-9]{0,19}$').hasMatch(episodeId)) {
      throw const BiliSailSourceFailure(
        'invalid_candidate',
        'A PGC history item does not contain a valid episode ID.',
      );
    }
    final video = entry.video;
    final videoCandidate = video != null && video.id.isValid
        ? _videoCandidate(video)
        : null;
    return _candidate(
      platformItemId: 'ep$episodeId',
      kind: 'bangumi',
      url: 'https://www.bilibili.com/bangumi/play/ep$episodeId',
      title: videoCandidate?.title ?? video?.title ?? entry.title,
      visibility: 'private',
      coverUrl: video?.coverUrl ?? entry.coverUrl,
      metadata: {
        ...?videoCandidate?.metadata,
        if (videoCandidate == null) ...{
          'authorName': video?.author ?? entry.author,
          'authorMid': ?video?.authorId?.value,
          'categoryName': ?video?.categoryName,
          'durationMs': ?video?.duration.inMilliseconds,
        },
        'watchedAtMs': entry.watchedAt.millisecondsSinceEpoch,
        'positionMs': entry.position.inMilliseconds,
        'cid': ?entry.part?.cid,
      },
    );
  }
  if (entry.video case final video?) {
    final videoCandidate = _videoCandidate(video);
    return _candidate(
      platformItemId: video.id.value,
      kind: 'video',
      url: videoCandidate.url,
      title: videoCandidate.title,
      publishedAt: video.publishedAt,
      visibility: 'private',
      metadata: {
        ...videoCandidate.metadata,
        'watchedAtMs': entry.watchedAt.millisecondsSinceEpoch,
        'positionMs': entry.position.inMilliseconds,
      },
    );
  }
  final id = entry.contentId;
  if (id == null || id.isEmpty) {
    throw const BiliSailSourceFailure(
      'invalid_candidate',
      'A history item does not contain its Bilibili content identity.',
    );
  }
  final (kind, itemId, url) = switch (entry.type) {
    HistoryContentType.live => (
      'live',
      'live$id',
      'https://live.bilibili.com/$id',
    ),
    HistoryContentType.article => (
      'article',
      'cv$id',
      ArticleAddress(ArticleKind.column, id).webUri.toString(),
    ),
    HistoryContentType.articleList => (
      'article',
      'rl$id',
      ArticleCollectionId(id).webUri.toString(),
    ),
    HistoryContentType.course => (
      'course',
      'course:${entry.courseSeason ? 'ss' : 'ep'}$id',
      CourseAddress(id, season: entry.courseSeason).webUrl,
    ),
    _ => throw const BiliSailSourceFailure(
      'invalid_candidate',
      'History entry is missing its video.',
    ),
  };
  return _candidate(
    platformItemId: itemId,
    kind: kind,
    url: url,
    title: entry.title,
    visibility: 'private',
    coverUrl: entry.coverUrl,
    metadata: {
      'authorName': entry.author,
      'authorMid': ?entry.authorId?.value,
      'watchedAtMs': entry.watchedAt.millisecondsSinceEpoch,
      'collectionArticleId': ?entry.collectionArticleId,
    },
  );
}

BiliSailSourceCandidate? _favoriteCandidate(HomeEntry entry) {
  // Favorite folders and unavailable resources remain in BiliSail's library;
  // they are not playable/recommendable items in the shared candidate pool.
  final id = entry.kind == HomeEntryKind.video ? entry.bvid : entry.id;
  if (id == null ||
      entry.kind == HomeEntryKind.folder ||
      entry.kind == HomeEntryKind.collection ||
      (entry.kind == HomeEntryKind.video && !VideoId(id).isValid)) {
    return null;
  }
  final (kind, url) = switch (entry.kind) {
    HomeEntryKind.video => ('video', 'https://www.bilibili.com/video/$id'),
    HomeEntryKind.season => (
      'bangumi',
      'https://www.bilibili.com/bangumi/play/ss$id',
    ),
    HomeEntryKind.live => ('live', 'https://live.bilibili.com/$id'),
    HomeEntryKind.dynamic => ('dynamic', 'https://t.bilibili.com/$id'),
    HomeEntryKind.folder ||
    HomeEntryKind.collection => throw StateError('Not a favorite candidate'),
  };
  return _candidate(
    platformItemId: switch (entry.kind) {
      HomeEntryKind.season => 'ss$id',
      HomeEntryKind.live => 'live$id',
      HomeEntryKind.dynamic => 'dynamic$id',
      _ => id,
    },
    kind: kind,
    url: url,
    title: entry.title,
    visibility: entry.isPrivate == true ? 'private' : 'public',
    description: entry.description,
    publishedAt: entry.publishedAt,
    favoritedAt: entry.favoritedAt,
    coverUrl: entry.coverUrl?.toString(),
    metadata: {
      'authorName': entry.authorName,
      'authorMid': ?entry.authorMid,
      'durationMs': ?entry.duration?.inMilliseconds,
      'cid': ?entry.previewCid,
      if (entry.playCountText.isNotEmpty) 'playCountText': entry.playCountText,
      if (entry.danmakuCountText.isNotEmpty)
        'danmakuCountText': entry.danmakuCountText,
      if (entry.areaName.isNotEmpty) 'area': entry.areaName,
    },
  );
}

BiliSailSourceCandidate _candidate({
  required String platformItemId,
  required String kind,
  required String url,
  required String title,
  String visibility = 'public',
  String? description,
  DateTime? publishedAt,
  DateTime? favoritedAt,
  String? coverUrl,
  Map<String, Object?> metadata = const {},
}) {
  final canonicalId = platformItemId.trim();
  if (canonicalId.isEmpty ||
      canonicalId.length > 128 ||
      !RegExp(r'^[A-Za-z0-9._:-]+$').hasMatch(canonicalId)) {
    throw const BiliSailSourceFailure(
      'invalid_candidate',
      'The Bilibili result does not contain a safe stable item ID.',
    );
  }
  final cleanTitle = _redactCredentials(title.trim());
  if (cleanTitle.isEmpty) {
    throw const BiliSailSourceFailure(
      'invalid_candidate',
      'The Bilibili result does not contain a public title.',
    );
  }
  final cleanDescription = _redactCredentials(description?.trim() ?? '');
  final cleanMetadata = <String, Object?>{};
  for (final entry in metadata.entries) {
    if (_isCredentialKey(entry.key)) continue;
    final value = entry.value;
    if (value is String) {
      cleanMetadata[entry.key] = _redactCredentials(value);
    } else if (value is num || value is bool) {
      cleanMetadata[entry.key] = value;
    }
  }
  if (_safeCoverUrl(coverUrl) case final safeCover?) {
    cleanMetadata['coverUrl'] = safeCover;
  }
  return BiliSailSourceCandidate._(
    platformItemId: canonicalId,
    kind: kind,
    url: url,
    favoritedAtMs: favoritedAt?.millisecondsSinceEpoch,
    title: cleanTitle,
    visibility: visibility,
    description: cleanDescription.isEmpty ? null : cleanDescription,
    publishedAtMs: publishedAt?.millisecondsSinceEpoch,
    metadata: cleanMetadata,
  );
}

String? _safeCoverUrl(String? value) {
  if (value == null || value.isEmpty) return null;
  final uri = Uri.tryParse(value);
  if (uri == null ||
      (uri.scheme != 'http' && uri.scheme != 'https') ||
      uri.userInfo.isNotEmpty ||
      uri.hasPort) {
    return null;
  }
  final host = uri.host.toLowerCase();
  if (!(host == 'bilibili.com' ||
      host.endsWith('.bilibili.com') ||
      host == 'hdslb.com' ||
      host.endsWith('.hdslb.com'))) {
    return null;
  }
  return Uri(scheme: 'https', host: host, path: uri.path).toString();
}

bool _isCredentialKey(String value) {
  final key = value.toLowerCase().replaceAll(RegExp(r'[-_]'), '');
  return const {
    'cookie',
    'setcookie',
    'sessdata',
    'bilijct',
    'csrf',
    'csrftoken',
    'authorization',
    'token',
    'accesstoken',
    'refreshtoken',
    'apikey',
    'password',
    'sessiontoken',
    'signature',
  }.contains(key);
}

String _redactCredentials(String value) => value.replaceAllMapped(
  RegExp(
    r'(cookie|sessdata|bili[_-]?jct|csrf(?:token)?|access[_-]?token|authorization)\s*[:=]\s*[^\s&]+',
    caseSensitive: false,
  ),
  (match) => '${match[1]}=[redacted]',
);
