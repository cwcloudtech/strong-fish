import 'package:dio/dio.dart';
import 'package:http_parser/http_parser.dart';

import 'api_client.dart';
import 'api_exception.dart';
import '../models/models.dart';

/// The API surface, grouped by domain. Mirrors sf-ui's api/services.js so both
/// clients call the same endpoints in the same shapes.
class SfApi {
  final ApiClient client;

  SfApi(this.client);

  Map<String, dynamic> _map(dynamic data) => data is Map<String, dynamic> ? data : const {};

  /// A JSON number read back as an int, whatever shape it arrived in.
  int _int(dynamic value) =>
      value is num ? value.toInt() : int.tryParse('${value ?? ''}') ?? 0;

  List<Map<String, dynamic>> _list(dynamic data) =>
      (data as List? ?? const []).whereType<Map<String, dynamic>>().toList();

  // --- config & auth ---

  Future<Map<String, dynamic>> config() async => _map((await client.dio.get('/config')).data);

  Future<LoginResult> login(String email, String password) async {
    final response = await client.dio.post('/users/login', data: {'email': email, 'password': password});
    return LoginResult.fromJson(_map(response.data));
  }

  /// Opens an account. [coach] records a claim, not a grant: a superadmin
  /// confirms it, and the account is an athlete until they do.
  Future<LoginResult> register({
    required String email,
    required String password,
    required String name,
    required String surname,
    required String locale,
    /// The other way to be somebody here: a member who would rather not sign
    /// up under their own name picks one instead. Either this or a name and
    /// surname; the API refuses neither.
    String username = '',
    bool coach = false,
    bool nutritionist = false,
  }) async {
    final response = await client.dio.post('/users', data: {
      'email': email,
      'password': password,
      'name': name,
      'surname': surname,
      'username': username,
      'coach': coach,
      'nutritionist': nutritionist,
      'locale': locale,
    });
    return LoginResult.fromJson(_map(response.data));
  }

  Future<User> me() async => User.fromJson(_map((await client.dio.get('/users/me')).data));

  Future<User> updateProfile(Map<String, dynamic> payload) async =>
      User.fromJson(_map((await client.dio.put('/users/me', data: payload)).data));

  Future<User> updatePicture(String picture) async => User.fromJson(
      _map((await client.dio.put('/users/me/picture', data: {'picture': picture, 'x': 50, 'y': 50})).data));

  Future<void> forgotPassword(String email) =>
      client.dio.post('/users/forgot-password', data: {'email': email});

  /// Finishes an MFA-gated login with an authenticator-app code. Security keys
  /// are web-only: the WebAuthn ceremony needs a browser, so the app offers TOTP
  /// and tells the user to use the web app for their key.
  Future<LoginResult> loginTotp(String challengeToken, String code) async {
    final response = await client.dio.post('/users/login/mfa/totp', data: {
      'challengeToken': challengeToken,
      'code': code,
    });
    return LoginResult.fromJson(_map(response.data));
  }

  // --- exercises & 1RMs ---

  Future<List<Exercise>> exercises() async =>
      _list((await client.dio.get('/exercises')).data).map(Exercise.fromJson).toList();

  Future<List<OneRm>> oneRms() async =>
      _list((await client.dio.get('/one-rms')).data).map(OneRm.fromJson).toList();

  Future<OneRm> setOneRm(String exerciseId, double value) async =>
      OneRm.fromJson(_map((await client.dio.put('/one-rms/$exerciseId', data: {'value': value})).data));

  Future<void> deleteOneRm(String exerciseId) => client.dio.delete('/one-rms/$exerciseId');

  // --- clubs ---

  Future<List<Club>> clubs() async =>
      _list((await client.dio.get('/clubs')).data).map(Club.fromJson).toList();

  // --- program authoring (coaches) ---

  Future<List<Program>> programs(String clubId) async =>
      _list((await client.dio.get('/clubs/$clubId/programs')).data).map(Program.fromJson).toList();

  /// The club's roster, for choosing who to hand a program to.
  Future<List<ClubMember>> clubMembers(String clubId) async =>
      _list((await client.dio.get('/clubs/$clubId/members')).data).map(ClubMember.fromJson).toList();

  /// Hands a program to one or more members in a single request.
  ///
  /// Plural because a coach starting a block runs it with a group: the API
  /// checks every member before writing any assignment, so a refusal leaves
  /// nobody half-assigned.
  Future<int> assignProgram(
    String clubId,
    String programId, {
    required List<String> userIds,
    String startDate = '',
    String note = '',
  }) async {
    final base = clubId.isEmpty ? '/programs' : '/clubs/$clubId/programs';
    final response = await client.dio.post('$base/$programId/assignments', data: {
      'userIds': userIds,
      if (startDate.isNotEmpty) 'startDate': startDate,
      if (note.isNotEmpty) 'note': note,
    });
    final data = response.data;
    return data is List ? data.length : 1;
  }

  /// Renames a program, rewrites its description and sets who may read it.
  ///
  /// All three go together because the API's PUT replaces them together: a
  /// payload that leaves the visibility out would republish a public program
  /// to its club, which is not what renaming it meant.
  Future<Program> updateProgram(
    String clubId,
    String programId, {
    required String name,
    required String description,
    required String visibility,
  }) async {
    final base = clubId.isEmpty ? '/programs' : '/clubs/$clubId/programs';
    final response = await client.dio.put('$base/$programId', data: {
      'name': name,
      'description': description,
      'visibility': visibility,
    });
    return Program.fromJson(_map(response.data));
  }

  Future<Program> createProgram(String clubId, String name, String description) async {
    final response = await client.dio
        .post('/clubs/$clubId/programs', data: {'name': name, 'description': description});
    return Program.fromJson(_map(response.data));
  }

  Future<ProgramDetail> program(String clubId, String programId) async =>
      ProgramDetail.fromJson(_map((await client.dio.get('/clubs/$clubId/programs/$programId')).data));

  Future<void> deleteProgram(String clubId, String programId) =>
      client.dio.delete('/clubs/$clubId/programs/$programId');

  /// Downloads the program as a document - a page or a sheet per week - and
  /// returns where it was saved.
  ///
  /// Rendered by the API rather than here: the loads on it are the ones the
  /// server computed, and a second implementation of the RPE chart on the
  /// phone could disagree with the screen it was exported from.
  ///
  /// [format] is 'pdf' or 'xlsx', and is the route's own extension - the file
  /// that arrives is named the way its contents are.
  Future<String> downloadProgram(
    String clubId,
    String programId, {
    required String directory,
    required String fileName,
    String format = 'pdf',
    String memberId = '',
    String locale = 'en',
  }) async {
    final base = clubId.isEmpty ? '/programs' : '/clubs/$clubId/programs';
    final path = '$directory/$fileName';
    await client.dio.download(
      '$base/$programId/export.$format',
      path,
      queryParameters: {
        if (memberId.isNotEmpty) 'memberId': memberId,
        'locale': locale,
      },
    );
    return path;
  }

  /// Downloads an assigned block with the member's feedback on it - the sheet
  /// a lifter sends their coach, and the one a coach reads away from the app.
  ///
  /// [week] limits it to that week; 0 is the whole block.
  Future<String> downloadAssignment(
    String assignmentId, {
    required String directory,
    required String fileName,
    String format = 'pdf',
    int week = 0,
    String dayId = '',
    String locale = 'en',
  }) async {
    final path = '$directory/$fileName';
    await client.dio.download(
      '/training/$assignmentId/export.$format',
      path,
      queryParameters: {
        if (week > 0) 'week': week,
        // The narrower of the two wins server-side, so sending both is the
        // session inside that week rather than a contradiction.
        if (dayId.isNotEmpty) 'day': dayId,
        'locale': locale,
      },
    );
    return path;
  }

  /// Leaving week/day at 0 continues the program's own numbering server-side,
  /// which is what adding sessions one after another wants.
  Future<ProgramDay> addDay(String clubId, String programId,
      {int week = 0, int day = 0, String title = ''}) async {
    final response = await client.dio.post('/clubs/$clubId/programs/$programId/days',
        data: {'week': week, 'day': day, 'title': title});
    return ProgramDay.fromJson(_map(response.data));
  }

  Future<void> deleteDay(String clubId, String programId, String dayId) =>
      client.dio.delete('/clubs/$clubId/programs/$programId/days/$dayId');

  Future<ProgramSet> saveSet(
    String clubId,
    String programId, {
    String? setId,
    String? dayId,
    required String exerciseId,
    required int reps,
    required String loadMode,
    double? rpe,
    double? percentage,
    double? absoluteLoad,
    String notes = '',
  }) async {
    // Only the field the mode uses is sent, so a set never carries a stale
    // number from a mode it isn't in.
    final data = {
      'exerciseId': exerciseId,
      'reps': reps,
      'loadMode': loadMode,
      'notes': notes,
      'rpe': loadMode == 'rpe' ? rpe : null,
      'percentage': loadMode == 'percentage' ? percentage : null,
      'absoluteLoad': loadMode == 'absolute' ? absoluteLoad : null,
    };
    final response = setId != null
        ? await client.dio.put('/clubs/$clubId/programs/$programId/sets/$setId', data: data)
        : await client.dio.post('/clubs/$clubId/programs/$programId/days/$dayId/sets', data: data);
    return ProgramSet.fromJson(_map(response.data));
  }

  Future<void> deleteSet(String clubId, String programId, String setId) =>
      client.dio.delete('/clubs/$clubId/programs/$programId/sets/$setId');

  // --- training ---

  Future<List<Assignment>> assignments() async =>
      _list((await client.dio.get('/training')).data).map(Assignment.fromJson).toList();

  Future<AssignmentDetail> assignment(String assignmentId) async =>
      AssignmentDetail.fromJson(_map((await client.dio.get('/training/$assignmentId')).data));

  Future<SetLog> logSet(
    String assignmentId,
    String setId, {
    int? actualReps,
    double? actualRpe,
    double? actualLoad,
    bool beltless = false,
    String comment = '',
    bool done = true,
    Map<String, dynamic>? vbt,
  }) async {
    final response = await client.dio.put('/training/$assignmentId/sets/$setId/log', data: {
      'actualReps': actualReps,
      'actualRpe': actualRpe,
      'actualLoad': actualLoad,
      'beltless': beltless,
      'comment': comment,
      'done': done,
      'vbt': ?vbt,
    });
    return SetLog.fromJson(_map(response.data));
  }

  /// Writes a sensor recording onto a set - only the vbt subtree (its own load,
  /// reps and velocities), never the member's Load or rep columns.
  Future<SetLog> logSetVBT(String assignmentId, String setId, Map<String, dynamic> vbt) async {
    final response = await client.dio.put('/training/$assignmentId/sets/$setId/vbt', data: vbt);
    return SetLog.fromJson(_map(response.data));
  }

  /// Exchanges the address of an object in a private bucket for one a player
  /// can actually open.
  ///
  /// The API serves those files itself and will not do so without knowing who
  /// is asking - which a video element cannot tell it. So the address in the
  /// post is exchanged here, with the session, for one carrying a short-lived
  /// signature.
  Future<String> mediaLink(String url) async {
    final path = url.replaceFirst(RegExp(r'^.*/v1'), '');
    final response = await client.dio.get('$path/link');
    return _rerootOnApi((_map(response.data)['url'] ?? '').toString());
  }

  /// Re-roots a signed playback link on the address this phone actually
  /// reaches.
  ///
  /// The API builds the link from its own `SF_API_URL` - whatever the server
  /// was told to call itself, which is not necessarily a name that resolves on
  /// the phone's network, and not necessarily how the member typed the address
  /// into the app. The signature covers the object, the viewer and the expiry
  /// and never the host, so moving the link onto the address the app is
  /// already talking to is safe, and is the difference between a video that
  /// plays and a blank frame.
  String _rerootOnApi(String signed) {
    final base = client.apiUrl;
    if (signed.isEmpty || base.isEmpty) return signed;
    final index = signed.indexOf('/v1/');
    return index < 0 ? signed : '$base${signed.substring(index)}';
  }

  /// Ticks a whole session off, or puts it back.
  ///
  /// One request rather than one per set: the API writes the flag onto every
  /// set of the day, keeping whatever each one already carried.
  Future<void> setDayDone(String assignmentId, String dayId, bool done) =>
      client.dio.put('/training/$assignmentId/days/$dayId/log', data: {'done': done});

  Future<Assignment> setAssignmentStatus(String assignmentId, String status) async => Assignment.fromJson(
      _map((await client.dio.put('/training/$assignmentId/status', data: {'status': status})).data));

  // --- social ---

  Future<Page<Post>> feed({int page = 0, bool discover = false}) async {
    final response = await client.dio.get(
      discover ? '/posts/discover' : '/posts',
      queryParameters: {'page': page, 'size': 20},
    );
    return Page.fromJson(_map(response.data), Post.fromJson);
  }

  /// Publishes a post. No links are sent: the API detects the first URL in
  /// the content and stores that, so there is one place a post's embed can
  /// come from and nothing for the two clients to disagree about.
  Future<Post> createPost({
    required String content,
    List<String> pictures = const [],
    String visibility = 'public',
    List<String> clubIds = const [],
  }) async {
    final response = await client.dio.post('/posts', data: {
      'content': content,
      'pictures': pictures,
      'visibility': visibility,
      'clubIds': clubIds,
    });
    return Post.fromJson(_map(response.data));
  }

  // --- connected devices ---

  /// The outside accounts that count a member's steps, and which ones they
  /// have connected.
  /// Fitness reads are rooted at /users/me for the member themselves, or at
  /// /users/{userId} for a coach, nutritionist or public visitor reading
  /// another athlete's data from their profile. Connect/pair writes never carry
  /// a userId - you only manage your own accounts.
  String _deviceBase(String userId) =>
      userId.isEmpty ? '/users/me/devices' : '/users/$userId/devices';

  Future<List<DeviceConnection>> deviceConnections({String userId = ''}) async {
    final response = await client.dio.get(_deviceBase(userId));
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => DeviceConnection.fromJson(_map(item))).toList();
  }

  /// Where the member's browser has to go to consent.
  ///
  /// A URL rather than a flow the app drives: consent belongs to the provider,
  /// and it happens in a real browser where the member can see whose login
  /// they are typing into.
  Future<String> deviceAuthorizeUrl(String provider) async {
    final response = await client.dio.get('/users/me/devices/$provider/authorize');
    return _map(response.data)['url']?.toString() ?? '';
  }

  Future<void> disconnectDevice(String provider) async {
    await client.dio.delete('/users/me/devices/$provider');
  }

  /// Pairs an account-paired provider (Stance) with an email and password.
  /// The password is used once, here, and never stored - only the grant the
  /// server gets back is.
  Future<void> pairDevice(String provider, String email, String password) async {
    await client.dio
        .post('/users/me/devices/$provider/pair', data: {'email': email, 'password': password});
  }

  /// Connects a key-paired provider (Garmin) with the member's personal API
  /// key. The key is kept on the server as the refresh credential.
  Future<void> pairDeviceKey(String provider, String apiKey) async {
    await client.dio.post('/users/me/devices/$provider/pair-key', data: {'apiKey': apiKey});
  }

  /// The member's last set of each lift a bar-speed provider tracked.
  Future<List<StanceSet>> barSpeed(String provider) async {
    final response = await client.dio.get('/users/me/devices/$provider/bar-speed');
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => StanceSet.fromJson(_map(item))).toList();
  }

  /// The most recent set of each lift, consolidated across sources - what
  /// StrongFish captured itself and what a connected tracker reports - each
  /// tagged by its source.
  Future<List<StanceSet>> barSpeedList() async {
    final response = await client.dio.get('/users/me/bar-speed');
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => StanceSet.fromJson(_map(item))).toList();
  }

  /// Posts a captured set's raw stream to StrongFish's own velocity engine and
  /// returns the computed set. Device-agnostic: the caller supplies the samples
  /// however they were captured (over Bluetooth, here). The server stores it
  /// and it shows in the consolidated panel.
  Future<StanceSet> analyzeBarSpeed({
    required String movement,
    required double load,
    required List<Map<String, double>> samples,
    String unit = 'kg',
    double sampleRateHz = 200,
    double givenRpe = 0,
    String setType = 'warmup',
    bool tempoVariation = false,
  }) async {
    final response = await client.dio.post('/users/me/bar-speed/analyze', data: {
      'movement': movement,
      'load': load,
      'unit': unit,
      'sampleRateHz': sampleRateHz,
      if (givenRpe > 0) 'givenRpe': givenRpe,
      'setType': setType,
      'tempoVariation': tempoVariation,
      'samples': samples,
    });
    return StanceSet.fromJson(_map(response.data));
  }


  /// Steps merged across every connected tracker: the API takes, for each day
  /// in the window, the largest count any of them recorded - so a day Garmin
  /// logged but Google Health did not still shows. No provider in the path; the
  /// unification lives in the API, the same endpoint the web app calls. The
  /// trackers that failed or had nothing come back in `issues`, for the console.
  ///
  /// [range] is one of 24h, 48h, week, month, 90d - the API names the windows,
  /// so the phone and the web app cannot mean different things by "a month".
  Future<StepSeries> deviceStepsAll(String range, {String userId = ''}) async {
    final response = await client.dio.get(
      '${_deviceBase(userId)}/steps',
      queryParameters: {'range': range},
    );
    return StepSeries.fromJson(_map(response.data));
  }

  /// Downloads one export of everything the member has connected - steps, heart
  /// rate, body composition, bar speed and the AI reading - as a picture or a
  /// PDF, and returns where it was saved. [format] is the route's own
  /// extension, so the file arrives named the way its contents are; [range] is
  /// the steps/heart window.
  Future<String> downloadAll({
    required String directory,
    required String fileName,
    String format = 'png',
    String range = 'week',
    String locale = 'en',
    String userId = '',
  }) async {
    final path = '$directory/$fileName';
    await client.dio.download(
      '${_deviceBase(userId)}/export.$format',
      path,
      queryParameters: {'range': range, 'locale': locale},
    );
    return path;
  }

  /// Heart rate merged across every connected tracker, the counterpart of
  /// [deviceStepsAll]: the API keeps, per day, the reading whose peak was
  /// highest. No provider in the path - the unification is the API's, shared
  /// with the web app - and the failed trackers come back in `issues`.
  Future<HeartSeries> deviceHeartRateAll(String range, {String userId = ''}) async {
    final response = await client.dio.get(
      '${_deviceBase(userId)}/heart-rate',
      queryParameters: {'range': range},
    );
    return HeartSeries.fromJson(_map(response.data));
  }

  /// Logged energy and protein from a food diary (Yazio, MyFitnessPal), over
  /// the same named windows the steps use. The response carries the daily
  /// averages and the member's targets alongside the per-day series.
  Future<NutritionSeries> deviceNutrition(String provider, String range, {String userId = ''}) async {
    final response = await client.dio.get(
      '${_deviceBase(userId)}/$provider/nutrition',
      queryParameters: {'range': range},
    );
    return NutritionSeries.fromJson(_map(response.data));
  }

  /// The member's ideal protein band and maintenance energy, computed from
  /// their body rather than any provider - so a member who tracks no food still
  /// gets a target. NeedsHeight is set when a height is the one thing missing.
  Future<NutritionTargets> deviceNutritionTargets({String userId = ''}) async {
    final response = await client.dio.get('${_deviceBase(userId)}/nutrition-targets');
    return NutritionTargets.fromJson(_map(response.data));
  }

  /// The latest reading of each measure the member's scale takes.
  Future<List<BodyMeasure>> deviceBodyComposition(String provider, {String userId = ''}) async {
    final response = await client.dio.get('${_deviceBase(userId)}/$provider/body-composition');
    final measures = _map(response.data)['measures'];
    if (measures is! List) return const [];
    return measures.map((item) => BodyMeasure.fromJson(_map(item))).toList();
  }

  /// The week of sleep from the best connected tracker, falling through the
  /// priority order (Google Health/Fitbit, then Withings, then Garmin) when one
  /// errors or has nothing. The response names the source used and lists, in
  /// `issues`, the sources that failed - for the debug console.
  Future<SleepWeek> deviceSleepAll({String userId = ''}) async {
    final response = await client.dio.get('${_deviceBase(userId)}/sleep');
    return SleepWeek.fromJson(_map(response.data));
  }

  /// What the AI made of the last ninety days of health data. A 404 is the
  /// ordinary "nobody has asked yet", which the caller reads as no reading.
  Future<HealthFeedback> healthFeedback(String provider, {String userId = ''}) async =>
      HealthFeedback.fromJson(_map((await client.dio.get('${_deviceBase(userId)}/$provider/feedback')).data));

  Future<HealthFeedback> generateHealthFeedback(String provider,
          {String connectionId = '', String userId = ''}) async =>
      HealthFeedback.fromJson(_map((await client.dio.post(
        '${_deviceBase(userId)}/$provider/feedback',
        queryParameters: {if (connectionId.isNotEmpty) 'connectionId': connectionId},
      ))
          .data));

  Future<void> deleteHealthFeedback(String provider) async {
    await client.dio.delete('/users/me/devices/$provider/feedback');
  }

  // --- video storage ---

  /// The member's own targets, in the order that decides where a posted link
  /// points, with the size one upload may be.
  Future<({List<Storage> storages, int maxSize})> storages() async {
    final data = _map((await client.dio.get('/users/me/storages')).data);
    final list = data['storages'];
    return (
      storages: (list is List ? list : const [])
          .whereType<Map<String, dynamic>>()
          .map(Storage.fromJson)
          .toList(),
      maxSize: _int(data['maxSize']),
    );
  }

  Future<void> addStorage(Map<String, dynamic> connection) async {
    await client.dio.post('/users/me/storages', data: connection);
  }

  Future<void> setStorage(String storageId, Map<String, dynamic> connection) async {
    await client.dio.put('/users/me/storages/$storageId', data: connection);
  }

  Future<void> deleteStorage(String storageId) async {
    await client.dio.delete('/users/me/storages/$storageId');
  }

  /// Which target is first decides where a posted link points, so the order
  /// is sent as a whole list.
  Future<void> reorderStorages(List<String> storageIds) async {
    await client.dio.put('/users/me/storages/order', data: {'storageIds': storageIds});
  }

  Future<List<AccessGrant>> storageShares(String storageId) async {
    final response = await client.dio.get('/users/me/storages/$storageId/shares');
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => AccessGrant.fromJson(_map(item))).toList();
  }

  /// [role] is "reader" (may play what is in it) or "writer" (may upload too).
  Future<List<AccessGrant>> shareStorage(String storageId, String userId, String role) async {
    final response = await client.dio
        .post('/users/me/storages/$storageId/shares', data: {'userId': userId, 'role': role});
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => AccessGrant.fromJson(_map(item))).toList();
  }

  Future<void> unshareStorage(String storageId, String userId) async {
    await client.dio.delete('/users/me/storages/$storageId/shares/$userId');
  }

  // --- the AI assistant ---

  /// The member's own connections, and the ones others shared with them.
  Future<List<AiConnection>> aiConnections() async {
    final response = await client.dio.get('/users/me/ai-connections');
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => AiConnection.fromJson(_map(item))).toList();
  }

  Future<List<AiProvider>> aiProviders() async {
    final response = await client.dio.get('/ai/providers');
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => AiProvider.fromJson(_map(item))).toList();
  }

  Future<AiConnection> addAiConnection(Map<String, dynamic> payload) async => AiConnection.fromJson(
      _map((await client.dio.post('/users/me/ai-connections', data: payload)).data));

  Future<AiConnection> setAiConnection(String connectionId, Map<String, dynamic> payload) async =>
      AiConnection.fromJson(
          _map((await client.dio.put('/users/me/ai-connections/$connectionId', data: payload)).data));

  Future<void> deleteAiConnection(String connectionId) async {
    await client.dio.delete('/users/me/ai-connections/$connectionId');
  }

  /// Which connection is first decides which subscription answers when
  /// nobody picks, so the order is sent as a whole list - one way for it to
  /// be wrong rather than two.
  Future<List<AiConnection>> reorderAiConnections(List<String> connectionIds) async {
    final response = await client.dio
        .put('/users/me/ai-connections/order', data: {'connectionIds': connectionIds});
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => AiConnection.fromJson(_map(item))).toList();
  }

  /// Who else may spend one of my connections.
  Future<List<AccessGrant>> aiShares(String connectionId) async {
    final response = await client.dio.get('/users/me/ai-connections/$connectionId/shares');
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => AccessGrant.fromJson(_map(item))).toList();
  }

  Future<List<AccessGrant>> shareAiConnection(String connectionId, String userId) async {
    final response = await client.dio.post(
      '/users/me/ai-connections/$connectionId/shares',
      data: {'userId': userId, 'role': 'user'},
    );
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => AccessGrant.fromJson(_map(item))).toList();
  }

  Future<void> unshareAiConnection(String connectionId, String userId) async {
    await client.dio.delete('/users/me/ai-connections/$connectionId/shares/$userId');
  }

  /// Asks a question. [conversationId] continues a stored thread; left blank,
  /// the answer starts one and comes back with its id.
  /// [connectionId] says which subscription to spend; left out, the API uses
  /// the member's default - which is what somebody with one key always wants.
  Future<Map<String, dynamic>> askAi(String message,
          {String conversationId = '', String connectionId = ''}) async =>
      _map((await client.dio.post('/ai/chat', data: {
        'message': message,
        if (conversationId.isNotEmpty) 'conversationId': conversationId,
        if (connectionId.isNotEmpty) 'connectionId': connectionId,
      }))
          .data);

  Future<List<AiConversation>> aiConversations() async {
    final response = await client.dio.get('/ai/conversations');
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => AiConversation.fromJson(_map(item))).toList();
  }

  Future<AiConversation> aiConversation(String conversationId) async => AiConversation.fromJson(
      _map((await client.dio.get('/ai/conversations/$conversationId')).data));

  Future<AiConversation> renameAiConversation(String conversationId, String title) async =>
      AiConversation.fromJson(
          _map((await client.dio.put('/ai/conversations/$conversationId', data: {'title': title})).data));

  Future<void> deleteAiConversation(String conversationId) async {
    await client.dio.delete('/ai/conversations/$conversationId');
  }

  /// Several at once, or the lot. A POST because a body on a DELETE is widely
  /// dropped on the way.
  Future<int> deleteAiConversations({List<String> ids = const [], bool all = false}) async {
    final response = await client.dio.post('/ai/conversations/delete', data: {'ids': ids, 'all': all});
    final deleted = _map(response.data)['deleted'];
    return deleted is num ? deleted.toInt() : int.tryParse('$deleted') ?? 0;
  }

  /// Mints the link anybody can read the thread with, or revokes it.
  Future<AiConversation> shareAiConversation(String conversationId) async => AiConversation.fromJson(
      _map((await client.dio.post('/ai/conversations/$conversationId/share')).data));

  Future<void> unshareAiConversation(String conversationId) async {
    await client.dio.delete('/ai/conversations/$conversationId/share');
  }

  /// The thread as a document, saved where the caller says.
  Future<String> downloadConversation(
    String conversationId, {
    required String directory,
    required String fileName,
    String format = 'pdf',
  }) async {
    final path = '$directory/$fileName';
    await client.dio.download('/ai/conversations/$conversationId/export.$format', path);
    return path;
  }

  /// A reading of one finished session, generated on demand and kept.
  Future<SessionFeedback> generateSessionFeedback(String assignmentId, String dayId, String locale,
          {String connectionId = ''}) async =>
      SessionFeedback.fromJson(_map((await client.dio.post(
        '/training/$assignmentId/days/$dayId/feedback',
        queryParameters: {
          'locale': locale,
          if (connectionId.isNotEmpty) 'connectionId': connectionId,
        },
      ))
          .data));

  /// One reading, by its own id: a session holds as many as were asked for.
  Future<void> deleteSessionFeedback(String assignmentId, String dayId, String feedbackId) async {
    await client.dio.delete('/training/$assignmentId/days/$dayId/feedback/$feedbackId');
  }

  // --- recording callbacks (webhook / websocket / mqtt) ---

  /// The member's own callbacks - the triggers the phone fires when a set
  /// starts. The secrets come back on each: the phone needs them to fire, and a
  /// callback points at the member's own device, shared with no one.
  Future<List<RecordingCallback>> callbacks() async {
    final response = await client.dio.get('/users/me/callbacks');
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => RecordingCallback.fromJson(_map(item))).toList();
  }

  Future<RecordingCallback> addCallback(Map<String, dynamic> payload) async => RecordingCallback.fromJson(
      _map((await client.dio.post('/users/me/callbacks', data: payload)).data));

  Future<RecordingCallback> setCallback(String callbackId, Map<String, dynamic> payload) async =>
      RecordingCallback.fromJson(
          _map((await client.dio.put('/users/me/callbacks/$callbackId', data: payload)).data));

  Future<void> deleteCallback(String callbackId) async {
    await client.dio.delete('/users/me/callbacks/$callbackId');
  }

  // --- administration (superadmin only) ---

  Future<Map<String, dynamic>> adminStats() async =>
      _map((await client.dio.get('/admin/stats')).data);

  Future<List<User>> adminUsers() async {
    final response = await client.dio.get('/admin/users');
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => User.fromJson(_map(item))).toList();
  }

  /// Changes one account's global role. This is the whole of what the phone
  /// offers: activating somebody, promoting a coach, banning an abuser - the
  /// three things worth being able to do away from a desk.
  ///
  /// The whole account goes up, not just the role. The endpoint replaces what
  /// it is given - email outright, name and surname through the JSONB patch -
  /// so a payload carrying the role alone asks it to blank the rest. It
  /// refuses, because an empty email is not a valid one, and the phone was
  /// told the email was invalid when nobody had touched it.
  Future<User> adminSetRole(User user, String role) async {
    final response = await client.dio.put('/admin/users/${user.id}', data: {
      'email': user.email,
      'name': user.name,
      'surname': user.surname,
      'role': role,
    });
    return User.fromJson(_map(response.data));
  }

  Future<void> adminDeleteUser(String userId) async {
    await client.dio.delete('/admin/users/$userId');
  }

  Future<List<ConnectionIp>> adminUserIps(String userId) async {
    final response = await client.dio.get('/admin/users/$userId/ips');
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => ConnectionIp.fromJson(_map(item))).toList();
  }

  Future<List<CoachApplicant>> adminCoachRequests() async {
    final response = await client.dio.get('/admin/coach-requests');
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => CoachApplicant.fromJson(_map(item))).toList();
  }

  Future<void> adminDecideCoachRequest(String userId, String status, String motive) async {
    await client.dio.put('/admin/coach-requests/$userId', data: {'status': status, 'motive': motive});
  }

  // --- the strength calculator ---

  /// Scores a total. Readable logged out, which is the point: working out what
  /// a total is worth is the question somebody asks before they have an
  /// account. Weights go up in kilograms; the screen converts pounds first.
  Future<StrengthResult> score({
    required String gender,
    required String division,
    required double bodyweight,
    required double squat,
    required double bench,
    required double deadlift,
  }) async {
    final response = await client.dio.post('/strength/score', data: {
      'gender': gender,
      'division': division,
      'bodyweight': bodyweight,
      'squat': squat,
      'bench': bench,
      'deadlift': deadlift,
    });
    return StrengthResult.fromJson(_map(response.data));
  }

  /// The calculator's form, pre-filled from this member's profile and recorded
  /// maxes. A signed-out caller gets an empty one back.
  Future<Map<String, dynamic>> strengthDefaults() async =>
      _map((await client.dio.get('/strength/defaults')).data);

  // --- media ---

  /// Uploads a video to the member's own storage and returns its URL.
  ///
  /// The file never lands in this app's database: the API forwards it to the
  /// bucket or Drive folder the member configured, and what comes back is a
  /// link. A member who has configured neither gets a 405, which surfaces as
  /// "set up your storage first" rather than as a failure.
  Future<String> uploadVideo(String path, {void Function(double)? onProgress}) {
    return _uploadMedia('/media/videos', path, onProgress: onProgress);
  }

  /// Uploads a recorded voice message. Separate from the video endpoint
  /// because the accepted types and the size cap differ.
  Future<String> uploadAudio(String path, {void Function(double)? onProgress}) {
    return _uploadMedia('/media/audio', path, onProgress: onProgress);
  }

  Future<String> _uploadMedia(String endpoint, String path, {void Function(double)? onProgress}) async {
    // The type has to be declared: the picker hands over a path, and dio sends
    // a part as application/octet-stream unless told otherwise - which the API
    // refused as "not something a browser can play", so every upload from the
    // phone failed while the same file uploaded fine from the web.
    final form = FormData.fromMap({
      'file': await MultipartFile.fromFile(path, contentType: _mediaTypeOf(path)),
    });
    final response = await client.dio.post(
      endpoint,
      data: form,
      // Generous on purpose: a video of a set, over whatever connection a gym
      // has, and the request is not done until the API has forwarded every
      // byte on to S3 or Drive. Ten minutes is far past any real upload and
      // still short enough that a dead connection reports something in the
      // end rather than spinning forever.
      options: Options(
        sendTimeout: const Duration(minutes: 10),
        receiveTimeout: const Duration(minutes: 10),
      ),
      onSendProgress: (sent, total) {
        if (total > 0) onProgress?.call(sent / total);
      },
    );
    final url = _map(response.data)['url'];
    if (url is! String || url.isEmpty) {
      // Returning an empty string here made a failed upload look like nothing
      // happened at all: the composer's guard dropped it silently, so the
      // member saw no link appear and no reason why.
      throw ApiException(
        i18nCode: 'errors.storageUploadFailed',
        statusCode: response.statusCode,
      );
    }
    return url;
  }

  /// The content type for a file, read off its extension.
  ///
  /// The list is the one the API accepts (its videoContentTypes and
  /// audioContentTypes); anything else is sent unlabelled and refused there,
  /// which is the right place for that answer to come from.
  MediaType? _mediaTypeOf(String path) {
    const types = {
      '.mp4': ['video', 'mp4'],
      '.webm': ['video', 'webm'],
      '.ogv': ['video', 'ogg'],
      '.mov': ['video', 'quicktime'],
      '.m4a': ['audio', 'mp4'],
      '.mp3': ['audio', 'mpeg'],
      '.aac': ['audio', 'aac'],
      '.wav': ['audio', 'wav'],
      '.ogg': ['audio', 'ogg'],
    };

    final dot = path.lastIndexOf('.');
    if (dot < 0) return null;
    final parts = types[path.substring(dot).toLowerCase()];
    return parts == null ? null : MediaType(parts[0], parts[1]);
  }

  // --- private messages ---

  Future<List<Conversation>> conversations() async {
    final response = await client.dio.get('/messages');
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => Conversation.fromJson(_map(item))).toList();
  }

  Future<int> unreadMessages() async {
    final response = await client.dio.get('/messages/unread');
    final value = _map(response.data)['unread'];
    return value is num ? value.toInt() : int.tryParse('$value') ?? 0;
  }

  /// Opens the thread with one member, which also marks it read.
  Future<Thread> thread(String userId) async {
    final response = await client.dio.get('/messages/with/$userId');
    return Thread.fromJson(_map(response.data));
  }

  Future<PrivateMessage> sendMessage(
    String userId, {
    String content = '',
    List<String> pictures = const [],
    String audio = '',
  }) async {
    final response = await client.dio.post('/messages/with/$userId', data: {
      'content': content,
      'pictures': pictures,
      'audio': audio,
    });
    return PrivateMessage.fromJson(_map(response.data));
  }

  /// Removes one private message. Its sender may take back what they wrote;
  /// a superadmin may remove anything. The API decides, and reports it as
  /// `deletable` on each message.
  Future<void> deleteMessage(String messageId) async {
    await client.dio.delete('/messages/$messageId');
  }

  Future<void> blockMember(String userId) async {
    await client.dio.post('/blocks/$userId');
  }

  // --- invitations ---

  Future<List<Invitation>> invitations() async {
    final response = await client.dio.get('/users/me/invitations');
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => Invitation.fromJson(_map(item))).toList();
  }

  Future<void> acceptInvitation(String id) async {
    await client.dio.post('/users/me/invitations/$id/accept');
  }

  Future<void> declineInvitation(String id) async {
    await client.dio.post('/users/me/invitations/$id/decline');
  }

  // --- the calendar ---

  /// The events this member may see: the open calendar plus their own clubs'
  /// dates. Readable logged out, though the app always has a session by the
  /// time it asks.
  Future<List<Event>> events({bool past = false}) async {
    final response = await client.dio.get('/events', queryParameters: past ? {'past': 1} : null);
    final data = response.data;
    if (data is! List) return const [];
    return data.map((item) => Event.fromJson(_map(item))).toList();
  }

  Future<Post> like(String postId, bool liked) async {
    final response =
        liked ? await client.dio.delete('/posts/$postId/like') : await client.dio.post('/posts/$postId/like');
    return Post.fromJson(_map(response.data));
  }

  Future<void> deletePost(String postId) => client.dio.delete('/posts/$postId');

  /// Moves a post between the public feed and one of its author's clubs.
  ///
  /// The content and pictures go with it because the API rewrites the whole
  /// post: sending only the visibility would blank the text. Links are left
  /// out on purpose - the API re-derives them from the content.
  /// Rewrites a post's text, keeping everything else as it is.
  ///
  /// The whole post is sent because the API replaces the payload rather than
  /// patching it: leaving the pictures and the clubs out would clear them.
  Future<Post> updatePost(Post post, String content) async {
    final response = await client.dio.put('/posts/${post.id}', data: {
      'content': content,
      'pictures': post.pictures,
      'visibility': post.visibility,
      'clubIds': post.clubIds,
    });
    return Post.fromJson(_map(response.data));
  }

  Future<Post> updatePostVisibility(Post post, String visibility, List<String> clubIds) async {
    final response = await client.dio.put('/posts/${post.id}', data: {
      'content': post.content,
      'pictures': post.pictures,
      'visibility': visibility,
      'clubIds': visibility == 'club' ? clubIds : const <String>[],
    });
    return Post.fromJson(_map(response.data));
  }

  Future<Page<Comment>> comments(String postId, {int page = 0}) async {
    final response =
        await client.dio.get('/posts/$postId/comments', queryParameters: {'page': page, 'size': 20});
    return Page.fromJson(_map(response.data), Comment.fromJson);
  }

  Future<Comment> addComment(String postId, String content) async => Comment.fromJson(
      _map((await client.dio.post('/posts/$postId/comments', data: {'content': content})).data));

  /// Rewrites a comment. Allowed for its author and for a superadmin, which is
  /// what the comment's own `editable` flag reports.
  Future<Comment> updateComment(String postId, String commentId, String content) async =>
      Comment.fromJson(_map(
        (await client.dio.put('/posts/$postId/comments/$commentId', data: {'content': content})).data,
      ));

  Future<void> deleteComment(String postId, String commentId) =>
      client.dio.delete('/posts/$postId/comments/$commentId');

  Future<void> report({
    required String targetType,
    required String targetId,
    required String reason,
    String comment = '',
  }) =>
      client.dio.post('/reports', data: {
        'targetType': targetType,
        'targetId': targetId,
        'reason': reason,
        'comment': comment,
      });

  // --- profiles ---

  /// Finds members, the way sf-ui's search page does: a free-text `terms`
  /// plus the fields you can narrow by, combined with AND.
  ///
  /// Nothing is filtered here. Who may be seen is decided inside the API's
  /// query, so the count that comes back is honest and a hidden profile was
  /// never in it. With no criteria at all it answers with everybody the caller
  /// may see, which is what makes the screen useful before anything is typed.
  Future<Page<MemberResult>> searchMembers({
    String terms = '',
    String name = '',
    String surname = '',
    String username = '',
    String email = '',
    int page = 0,
  }) async {
    final criteria = {
      'terms': terms,
      'name': name,
      'surname': surname,
      'username': username,
      'email': email,
    }..removeWhere((_, value) => value.trim().isEmpty);

    final response = await client.dio.get('/search/members', queryParameters: {
      for (final entry in criteria.entries) entry.key: entry.value.trim(),
      'page': page,
      'size': 20,
    });
    return Page.fromJson(_map(response.data), MemberResult.fromJson);
  }

  Future<PublicProfile> profile(String handle) async =>
      PublicProfile.fromJson(_map((await client.dio.get('/profiles/$handle')).data));

  Future<Page<Post>> profilePosts(String handle, {int page = 0}) async {
    final response =
        await client.dio.get('/profiles/$handle/posts', queryParameters: {'page': page, 'size': 20});
    return Page.fromJson(_map(response.data), Post.fromJson);
  }

  Future<void> follow(String handle, bool following) => following
      ? client.dio.delete('/profiles/$handle/follow')
      : client.dio.post('/profiles/$handle/follow');
}
