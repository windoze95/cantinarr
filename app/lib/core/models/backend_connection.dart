/// Service types that are media servers: places users sign in to watch, as
/// opposed to the arrs and download clients Cantinarr drives. Access to one
/// is grant-only, so an instance of these types is listed for a requester only
/// when an admin granted it. Jellyfin, Emby, and Audiobookshelf hold accounts Cantinarr
/// creates; Plex holds shares Cantinarr sends to the user's Plex email.
const mediaServerServiceTypes = {'jellyfin', 'emby', 'plex', 'audiobookshelf'};

/// Service types that watch a media server's playback: Tautulli (Plex) and
/// Tracearr (Plex, Jellyfin, Emby). Admin-only infrastructure with a global
/// default, never granted per user; both feed the shared Monitoring module.
const watchHistoryServiceTypes = {'tautulli', 'tracearr'};

/// Represents a configured service instance (Radarr or Sonarr).
class ServiceInstance {
  final String id;
  final String serviceType;
  final String name;
  final bool isDefault;

  /// Personal request assignment, separate from administrator navigation.
  /// Null preserves compatibility with servers predating assignment metadata.
  final bool? assigned;
  final bool? requestDefault;

  /// Whether this exact instance has completed-media path mappings. Null means
  /// the server predates per-instance download capabilities.
  final bool? mediaDownloads;

  const ServiceInstance({
    required this.id,
    required this.serviceType,
    required this.name,
    this.isDefault = false,
    this.assigned,
    this.requestDefault,
    this.mediaDownloads,
  });

  factory ServiceInstance.fromJson(Map<String, dynamic> json) =>
      ServiceInstance(
        id: json['id'] as String,
        serviceType: json['service_type'] as String,
        name: json['name'] as String,
        isDefault: json['is_default'] as bool? ?? false,
        assigned: json['assigned'] as bool?,
        requestDefault: json['request_default'] as bool?,
        mediaDownloads: json['media_downloads'] as bool?,
      );

  Map<String, dynamic> toJson() => {
        'id': id,
        'service_type': serviceType,
        'name': name,
        'is_default': isDefault,
        if (assigned != null) 'assigned': assigned,
        if (requestDefault != null) 'request_default': requestDefault,
        if (mediaDownloads != null) 'media_downloads': mediaDownloads,
      };
}

/// Represents the active connection to a Cantinarr backend server.
class BackendConnection {
  final String serverUrl;
  final String accessToken;
  final String refreshToken;
  final String? serverName;

  /// The running server version, reported by /api/config.
  final String? serverVersion;

  /// The oldest app build the server still fully supports, reported by
  /// /api/config as min_app_version. Drives a warn-only skew banner.
  final String? minAppVersion;
  final AvailableServices services;
  final List<ServiceInstance> instances;

  /// Whether the AI-remediation feature is enabled server-side.
  final bool issuesEnabled;

  /// Whether the user-facing "Report a problem" affordance should be shown.
  final bool allowReporting;

  /// Whether the server has a Plex instance at all. A user who holds no Plex
  /// grant still sees the access guide on this alone, so they can share the
  /// email their invite should go to and have their admin told.
  final bool plexAccessRequestable;

  /// Whether an Uptime Kuma status page is connected, so the app reads
  /// /api/server-status. The instance itself is listed for admins only.
  final bool serverStatus;

  /// External book/music metadata can be browsed by admins before setup.
  final bool adminCatalogBrowsing;

  /// Localized metadata languages advertised by this server; empty on older servers.
  final List<String> metadataLanguages;
  final bool metadataLanguageTags;

  /// Supports linking accounts independently from managing their access.
  final bool mediaAccountManagement;

  /// Imports create new users; existing identities require explicit linking.
  final bool mediaUserImportExplicitLinking;
  final bool mediaLibraryAvailability;

  /// Server supports paired Apple TV handoffs.
  final bool appleTvRemote;
  final bool tvMatchCorrections;
  final bool tvLibraryNavigation;
  final bool requestQuotas;
  final bool requesterTagging;
  final bool instanceAssignments;
  final bool radarrRequestDestinations;
  final bool sonarrRequestDestinations;

  bool supportsDestinations(String service) => switch (service) {
        'radarr' => radarrRequestDestinations,
        'sonarr' => sonarrRequestDestinations,
        _ => false,
      };

  /// Fresh-install admin discovery stays visible until the first instance.
  final bool initialInstanceSetup;
  final bool downloadsActivity;
  final String downloadsUserScope;

  /// Whether covers mark titles whose library copy measures 4K, as an
  /// admin chose for the whole server.
  final bool cover4KBadges;

  /// Null means the server predates Discover visibility preferences.
  final List<String>? hiddenDiscoverTabs;

  /// Only a successful config read can establish that a service is absent.
  /// An offline session snapshot does not qualify for setup controls.
  final bool configConfirmed;

  const BackendConnection({
    required this.serverUrl,
    required this.accessToken,
    required this.refreshToken,
    this.serverName,
    this.serverVersion,
    this.minAppVersion,
    this.services = const AvailableServices(),
    this.instances = const [],
    this.issuesEnabled = false,
    this.allowReporting = false,
    this.plexAccessRequestable = false,
    this.serverStatus = false,
    this.adminCatalogBrowsing = false,
    this.metadataLanguages = const [],
    this.metadataLanguageTags = false,
    this.mediaAccountManagement = false,
    this.mediaUserImportExplicitLinking = false,
    this.mediaLibraryAvailability = false,
    this.appleTvRemote = false,
    this.tvMatchCorrections = false,
    this.tvLibraryNavigation = false,
    this.requestQuotas = false,
    this.requesterTagging = false,
    this.instanceAssignments = false,
    this.radarrRequestDestinations = false,
    this.sonarrRequestDestinations = false,
    this.initialInstanceSetup = false,
    this.downloadsActivity = false,
    this.downloadsUserScope = 'all',
    this.cover4KBadges = false,
    this.hiddenDiscoverTabs,
    this.configConfirmed = false,
  });

  BackendConnection copyWith({
    String? serverUrl,
    String? accessToken,
    String? refreshToken,
    String? serverName,
    String? serverVersion,
    String? minAppVersion,
    AvailableServices? services,
    List<ServiceInstance>? instances,
    bool? issuesEnabled,
    bool? allowReporting,
    bool? plexAccessRequestable,
    bool? serverStatus,
    bool? adminCatalogBrowsing,
    List<String>? metadataLanguages,
    bool? metadataLanguageTags,
    bool? mediaAccountManagement,
    bool? mediaUserImportExplicitLinking,
    bool? mediaLibraryAvailability,
    bool? appleTvRemote,
    bool? tvMatchCorrections,
    bool? tvLibraryNavigation,
    bool? requestQuotas,
    bool? requesterTagging,
    bool? instanceAssignments,
    bool? radarrRequestDestinations,
    bool? sonarrRequestDestinations,
    bool? initialInstanceSetup,
    bool? downloadsActivity,
    String? downloadsUserScope,
    bool? cover4KBadges,
    List<String>? hiddenDiscoverTabs,
    bool clearHiddenDiscoverTabs = false,
    bool? configConfirmed,
  }) =>
      BackendConnection(
        serverUrl: serverUrl ?? this.serverUrl,
        accessToken: accessToken ?? this.accessToken,
        refreshToken: refreshToken ?? this.refreshToken,
        serverName: serverName ?? this.serverName,
        serverVersion: serverVersion ?? this.serverVersion,
        minAppVersion: minAppVersion ?? this.minAppVersion,
        adminCatalogBrowsing: adminCatalogBrowsing ?? this.adminCatalogBrowsing,
        metadataLanguages: metadataLanguages ?? this.metadataLanguages,
        metadataLanguageTags: metadataLanguageTags ?? this.metadataLanguageTags,
        appleTvRemote: appleTvRemote ?? this.appleTvRemote,
        tvMatchCorrections: tvMatchCorrections ?? this.tvMatchCorrections,
        tvLibraryNavigation: tvLibraryNavigation ?? this.tvLibraryNavigation,
        requestQuotas: requestQuotas ?? this.requestQuotas,
        requesterTagging: requesterTagging ?? this.requesterTagging,
        instanceAssignments: instanceAssignments ?? this.instanceAssignments,
        radarrRequestDestinations:
            radarrRequestDestinations ?? this.radarrRequestDestinations,
        sonarrRequestDestinations:
            sonarrRequestDestinations ?? this.sonarrRequestDestinations,
        initialInstanceSetup: initialInstanceSetup ?? this.initialInstanceSetup,
        downloadsActivity: downloadsActivity ?? this.downloadsActivity,
        downloadsUserScope: downloadsUserScope ?? this.downloadsUserScope,
        cover4KBadges: cover4KBadges ?? this.cover4KBadges,
        mediaAccountManagement:
            mediaAccountManagement ?? this.mediaAccountManagement,
        mediaLibraryAvailability:
            mediaLibraryAvailability ?? this.mediaLibraryAvailability,
        mediaUserImportExplicitLinking: mediaUserImportExplicitLinking ??
            this.mediaUserImportExplicitLinking,
        hiddenDiscoverTabs: clearHiddenDiscoverTabs
            ? null
            : hiddenDiscoverTabs ?? this.hiddenDiscoverTabs,
        configConfirmed: configConfirmed ?? this.configConfirmed,
        services: services ?? this.services,
        instances: instances ?? this.instances,
        issuesEnabled: issuesEnabled ?? this.issuesEnabled,
        allowReporting: allowReporting ?? this.allowReporting,
        plexAccessRequestable:
            plexAccessRequestable ?? this.plexAccessRequestable,
        serverStatus: serverStatus ?? this.serverStatus,
      );

  /// Get all Radarr instances.
  List<ServiceInstance> get radarrInstances =>
      instances.where((i) => i.serviceType == 'radarr').toList();

  /// Get all Sonarr instances.
  List<ServiceInstance> get sonarrInstances =>
      instances.where((i) => i.serviceType == 'sonarr').toList();

  /// Get all Chaptarr (books) instances. The backend only includes a chaptarr
  /// instance in this list for users an admin has explicitly granted access, so
  /// its mere presence means the user may see the Books module.
  List<ServiceInstance> get chaptarrInstances =>
      instances.where((i) => i.serviceType == 'chaptarr').toList();

  /// Get all Lidarr (music) instances. Like Chaptarr, the backend only
  /// includes a lidarr instance for users an admin has explicitly granted
  /// access, so its mere presence means the user may see the Music module.
  List<ServiceInstance> get lidarrInstances =>
      instances.where((i) => i.serviceType == 'lidarr').toList();

  /// Get all download client instances, usenet clients (SABnzbd, NZBGet)
  /// before torrent clients (qBittorrent, Transmission, Deluge, ruTorrent);
  /// the server's order is preserved within each group. Every
  /// download-client menu and the aggregate "All" view list clients in this
  /// order.
  List<ServiceInstance> get downloadInstances {
    const usenet = {'sabnzbd', 'nzbget'};
    const torrent = {'qbittorrent', 'transmission', 'deluge', 'rutorrent'};
    return [
      ...instances.where((i) => usenet.contains(i.serviceType)),
      ...instances.where((i) => torrent.contains(i.serviceType)),
    ];
  }

  List<ServiceInstance> get tdarrInstances =>
      instances.where((i) => i.serviceType == 'tdarr').toList();

  /// Get all watch-history (Tautulli, Tracearr) instances, in server order.
  List<ServiceInstance> get watchHistoryInstances => instances
      .where((i) => watchHistoryServiceTypes.contains(i.serviceType))
      .toList();

  /// Get all media-server (Jellyfin, Emby, Plex) instances. The backend lists
  /// one for a requester only when an admin granted them access, so its mere
  /// presence means the user may get access there and the menu should offer
  /// the media server access guide.
  List<ServiceInstance> get mediaServerInstances => instances
      .where((i) => mediaServerServiceTypes.contains(i.serviceType))
      .toList();

  /// Whether the access guide has anything to show: a granted media server,
  /// or a Plex server the user can ask for.
  bool get mediaAccessGuideVisible =>
      mediaServerInstances.isNotEmpty || plexAccessRequestable;

  /// The media-server types the guide is titled after: the granted ones,
  /// plus Plex when it can be asked for.
  Set<String> get mediaAccessGuideTypes => {
        for (final i in mediaServerInstances) i.serviceType,
        if (plexAccessRequestable) 'plex',
      };

  /// Whether downloads are configured for [instanceId]. New servers report
  /// this per instance. Fall back to the legacy global capability only when no
  /// instance carries the new field, so one configured sibling cannot enable
  /// controls for another instance.
  bool mediaDownloadsEnabledFor(String? instanceId) {
    ServiceInstance? target;
    if (instanceId != null) {
      for (final instance in instances) {
        if (instance.id == instanceId) {
          target = instance;
          break;
        }
      }
    }
    if (target?.mediaDownloads != null) return target!.mediaDownloads!;
    if (instances.any((instance) => instance.mediaDownloads != null)) {
      return false;
    }
    return services.mediaDownloads;
  }

  /// Get the default Radarr instance, if any.
  ServiceInstance? get defaultRadarrInstance {
    final radarr = radarrInstances;
    if (radarr.isEmpty) return null;
    return radarr.firstWhere((i) => i.isDefault, orElse: () => radarr.first);
  }

  /// Get the default Sonarr instance, if any.
  ServiceInstance? get defaultSonarrInstance {
    final sonarr = sonarrInstances;
    if (sonarr.isEmpty) return null;
    return sonarr.firstWhere((i) => i.isDefault, orElse: () => sonarr.first);
  }

  /// Get the default Chaptarr instance, if any (the user's granted instance).
  ServiceInstance? get defaultChaptarrInstance {
    final chaptarr = chaptarrInstances;
    if (chaptarr.isEmpty) return null;
    return chaptarr.firstWhere((i) => i.isDefault,
        orElse: () => chaptarr.first);
  }

  /// Get the default Lidarr instance, if any (the user's granted instance).
  ServiceInstance? get defaultLidarrInstance {
    final lidarr = lidarrInstances;
    if (lidarr.isEmpty) return null;
    return lidarr.firstWhere((i) => i.isDefault, orElse: () => lidarr.first);
  }
}

/// Which services the backend has configured.
class AvailableServices {
  final bool radarr;
  final bool sonarr;
  final bool chaptarr;
  final bool lidarr;
  final bool ai;
  final bool tmdb;
  final bool trakt;
  final bool mediaDownloads;

  const AvailableServices({
    this.radarr = false,
    this.sonarr = false,
    this.chaptarr = false,
    this.lidarr = false,
    this.ai = false,
    this.tmdb = false,
    this.trakt = false,
    this.mediaDownloads = false,
  });

  factory AvailableServices.fromJson(Map<String, dynamic> json) =>
      AvailableServices(
        radarr: json['radarr'] as bool? ?? false,
        sonarr: json['sonarr'] as bool? ?? false,
        chaptarr: json['chaptarr'] as bool? ?? false,
        lidarr: json['lidarr'] as bool? ?? false,
        ai: json['ai'] as bool? ?? false,
        tmdb: json['tmdb'] as bool? ?? false,
        trakt: json['trakt'] as bool? ?? false,
        mediaDownloads: json['media_downloads'] as bool? ?? false,
      );

  Map<String, dynamic> toJson() => {
        'radarr': radarr,
        'sonarr': sonarr,
        'chaptarr': chaptarr,
        'lidarr': lidarr,
        'ai': ai,
        'tmdb': tmdb,
        'trakt': trakt,
        'media_downloads': mediaDownloads,
      };
}
