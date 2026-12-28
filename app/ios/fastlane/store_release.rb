require "json"
require "time"
require "timeout"
require_relative "gallery"

class StoreRelease
  APP = "6744379934"
  EDIT = %w[PREPARE_FOR_SUBMISSION READY_FOR_REVIEW].freeze
  REVIEW = %w[WAITING_FOR_REVIEW IN_REVIEW COMPLETING COMPLETE].freeze
  class Unsafe < StandardError; end

  # Both Spaceship retry layers replay POST/PATCH. Scope this to the lane's
  # token client; reconcile an uncertain mutation by reading, never replaying.
  module SingleAttempt
    def with_retry(*) = yield
    def with_asc_retry(*) = yield
  end

  def self.run(client, operation)
    workspace = ENV.fetch("GITHUB_WORKSPACE")
    Dir.chdir(workspace) do
      read = ->(name) { JSON.parse(File.read("#{name}.json")) }
      guard = -> { raise Unsafe unless system("python3", "scripts/ios_evidence.py", "guard") }
      store = new(client.extend(SingleAttempt), read.call("release"), "frozen/app/ios/fastlane", guard)
      case operation
      when :listing then store.listing
      when :prepare then store.prepare(ENV.fetch("MODE"))
      when :submit then store.submit(read.call("intent/release"))
      when :coordinate then store.coordinate(read.call("submission"))
      when :release then store.release(read.call("intent/release"))
      when :status then puts JSON.generate(store.status(read.call("submission")))
      end
    end
  rescue StandardError => e
    # Never print ASC bodies (review contact), signed URLs or key material.
    raise Unsafe, "iOS #{operation} stopped at #{e.backtrace.first.split(':in').first}", cause: nil
  end

  def initialize(client, source, root, guard, pause: ->(n) { sleep n })
    @client, @source, @root, @guard, @pause = client, source, root, guard, pause
    @version = source.fetch("version")
    check(@version.match?(/\A\d+\.\d+\.\d+\z/) && Gem::Version.new(@version) > Gem::Version.new("1.4.2"))
  end

  def check(value)
    raise Unsafe, "Inconsistent App Store evidence" unless value
    value
  end

  def only(rows)
    check(rows.size == 1)
    rows.first
  end

  def id(row, kind)
    check(row.fetch("type") == kind && row.fetch("id").match?(/\A[\w.-]+\z/))
    row["id"]
  end

  def ref(type, key) = { "type" => type, "id" => key }
  def attrs(row) = row.fetch("attributes")
  def link(row, name) = row.fetch("relationships").fetch(name).fetch("data")
  def get(path) = @client.get("v1/#{path}").body.fetch("data")

  def all(path)
    url = "v1/#{path}"
    rows, seen = [], []
    total = nil
    while url
      check(!seen.include?(url))
      seen << url
      page = @client.get(url).body
      total ||= page.dig("meta", "paging", "total")
      check(total.is_a?(Integer) && total == page.dig("meta", "paging", "total"))
      rows.concat(page.fetch("data"))
      url = page.dig("links", "next")
      check(!url || url.start_with?("https://api.appstoreconnect.apple.com/v1/#{path.split('?').first}?"))
    end
    check(rows.size == total && rows.map { |r| r.fetch("id") }.uniq.size == total)
    rows
  end

  def locales(parent, kind)
    rows = all("#{parent}/#{kind}")
    result = rows.to_h { |r| [attrs(r).fetch("locale"), id(r, kind)] }
    check(result.size == rows.size && result.key?("en-US"))
    result
  end

  def mutate(method, path, data, &guard)
    guard ? guard.call : editable!
    return @client.delete("v1/#{path}") if method == :delete
    @client.public_send(method, "v1/#{path}", { "data" => data })&.body&.fetch("data")
  end

  def payload(data, attributes, relationships)
    data["attributes"] = attributes unless attributes.empty?
    data["relationships"] = relationships.transform_values { |v| { "data" => v } } unless relationships.empty?
    data
  end

  def patch(kind, key, attributes, relationships = {}, &guard)
    mutate(:patch, "#{kind}/#{key}", payload(ref(kind, key), attributes, relationships), &guard)
  end

  def create(kind, attributes, relationships, &guard)
    mutate(:post, kind, payload({ "type" => kind }, attributes, relationships), &guard)
  end

  def versions
    all("apps/#{APP}/appStoreVersions?filter[platform]=IOS").each do |v|
      check(attrs(v)["platform"] == "IOS")
    end
  end

  def version!(states, mode = @mode)
    linked = only(versions.select { |row| attrs(row)["versionString"] == @version })
    check(id(linked, "appStoreVersions") == @vid && states.include?(attrs(linked)["appVersionState"]) &&
          attrs(linked)["releaseType"] == mode)
    v = get("appStoreVersions/#{@vid}?include=app")
    a = attrs(v)
    check(id(v, "appStoreVersions") == @vid && link(v, "app") == ref("apps", APP) &&
          a["versionString"] == @version && a["platform"] == "IOS" && a["reviewType"] == "APP_STORE" &&
          states.include?(a["appVersionState"]) && a["releaseType"] == mode && !a["earliestReleaseDate"])
    a
  end

  def reviews!
    rows = all("apps/#{APP}/reviewSubmissions?filter[platform]=IOS&include=appStoreVersionForReview")
    rows.reject! do |r|
      check(attrs(r)["platform"] == "IOS")
      attrs(r)["state"] == "COMPLETE" && link(r, "appStoreVersionForReview")&.fetch("id") != @vid
    end
    return check(rows.empty?) unless @review
    review = only(rows)
    check(id(review, "reviewSubmissions") == @review)
    review
  end

  def editable!(edit_info: false, attaching: nil)
    @guard.call
    yield if block_given?
    readiness! if @production
    if @localizations
      copy_links!(edit_info: edit_info)
    elsif @gallery_locale
      check(locales("appStoreVersions/#{@vid}", "appStoreVersionLocalizations").fetch("en-US") == @gallery_locale)
    end
    if @source.key?("apple_build")
      current = get("appStoreVersions/#{@vid}/relationships/build")
      target = build!
      check(attaching ? (current.nil? && target == attaching) : (current.nil? || current == target))
    end
    reviews!
    version!(EDIT)
    check(current_phase == @phase) if defined?(@phase)
  end

  def text(name)
    File.read("#{@root}/metadata/#{name}.txt", encoding: "UTF-8").gsub("\r\n", "\n").strip
  end

  def content
    @content ||= begin
      info = { "name" => "name", "subtitle" => "subtitle", "privacyPolicyUrl" => "privacy_url" }
      copy = { "description" => "description", "keywords" => "keywords", "marketingUrl" => "marketing_url",
               "promotionalText" => "promotional_text", "supportUrl" => "support_url", "whatsNew" => "release_notes" }
      [info, copy].each { |map| map.transform_values! { |key| text("en-US/#{key}") } }
      notes = copy["whatsNew"]
      heading, body = notes.split("\n", 2)
      check(heading == "Cantinarr #{@version}" && !body.to_s.strip.empty? && notes.length <= 4000)
      [info, copy, text("en-US/copyright"), text("primary_category"), text("secondary_category"), originals]
    end
  end

  def app_info!
    infos = all("apps/#{APP}/appInfos?include=primaryCategory,secondaryCategory")
    current = infos.reject { |r| %w[READY_FOR_DISTRIBUTION REPLACED_WITH_NEW_INFO].include?(attrs(r)["state"]) }
    row = only(current.empty? ? infos.select { |r| attrs(r)["state"] == "READY_FOR_DISTRIBUTION" } : current)
    iid = id(row, "appInfos")
    check(!@info || @info == iid)
    @info = iid
    row
  end

  # A detached localization can still answer its direct GET. Pin the parent's
  # current en-US links and repeat that lookup inside the mutation guard.
  def copy_links!(edit_info: false)
    row = app_info!
    check(EDIT.include?(attrs(row)["state"])) if edit_info
    info_id = locales("appInfos/#{@info}", "appInfoLocalizations").fetch("en-US")
    copy_id = locales("appStoreVersions/#{@vid}", "appStoreVersionLocalizations").fetch("en-US")
    check(!@gallery_locale || @gallery_locale == copy_id)
    @localizations ||= [info_id, copy_id]
    check(@localizations == [info_id, copy_id])
    row
  end

  def copy!(write: false)
    info, copy, copyright, primary, secondary = content
    row = copy_links!
    info_id, copy_id = @localizations
    categories = { "primaryCategory" => ref("appCategories", primary), "secondaryCategory" => ref("appCategories", secondary) }
    unless categories.all? { |k, v| link(row, k) == v }
      check(write && EDIT.include?(attrs(row)["state"]))
      patch_listing("appInfos", @info, {}, categories)
    end
    [["appInfoLocalizations", info_id, info], ["appStoreVersionLocalizations", copy_id, copy],
     ["appStoreVersions", @vid, { "copyright" => copyright }]].each do |type, key, expected|
      remote = get("#{type}/#{key}")
      check(id(remote, type) == key && (type == "appStoreVersions" || attrs(remote)["locale"] == "en-US"))
      changed = expected.reject { |k, v| attrs(remote)[k] == v }
      next if changed.empty?
      check(write && (type != "appInfoLocalizations" || EDIT.include?(attrs(row)["state"])))
      patch_listing(type, key, changed)
    end
  end

  # Only an immediate loss across a confirmed edit can authorize repair.
  # Pin absence for subsequent edits and restore once after the copy readback.
  def patch_listing(type, key, attributes, relationships = {})
    result = patch(type, key, attributes, relationships) do
      editable!(edit_info: %w[appInfos appInfoLocalizations].include?(type), attaching: relationships["build"])
    end
    after = current_phase
    return if after == @phase

    check(@phase && after.nil? && result && id(result, type) == key)
    check(attributes.all? { |name, value| attrs(result)[name] == value })
    check(relationships.all? { |name, value| link(result, name) == value })
    @phase = nil
    @repair_phase = true
  end

  def listing(mode = "AFTER_APPROVAL", production: false)
    check(%w[AFTER_APPROVAL MANUAL].include?(mode))
    @production = production
    content
    rows = versions
    live = only(rows.select { |v| attrs(v)["appVersionState"] == "READY_FOR_DISTRIBUTION" })
    check(Gem::Version.new(attrs(live).fetch("versionString")) < Gem::Version.new(@version))
    lid = id(live, "appStoreVersions")
    previous = locales("appStoreVersions/#{lid}", "appStoreVersionLocalizations").fetch("en-US")
    old = attrs(get("appStoreVersionLocalizations/#{previous}")).fetch("whatsNew")
    check(old.sub(/\ACantinarr [\d.]+\s*/, "").split != content[1]["whatsNew"].split("\n", 2).last.split)
    pending = rows.reject { |v| %w[READY_FOR_DISTRIBUTION REPLACED_WITH_NEW_VERSION].include?(attrs(v)["appVersionState"]) }
    if pending.empty?
      gallery(lid)
      v = create("appStoreVersions", { "versionString" => @version, "platform" => "IOS", "releaseType" => mode },
                 "app" => ref("apps", APP)) do
        @guard.call
        reviews!
        # The new version has no review-detail endpoint until it exists.
        readiness!(lid) if production
        check(versions == rows)
        build! if production || @source.key?("apple_build")
      end
    else
      v = only(pending)
    end
    @vid = id(v, "appStoreVersions")
    @mode = attrs(v)["releaseType"]
    check(@mode == mode || (@mode == "AFTER_APPROVAL" && mode == "MANUAL"))
    editable!
    @phase = current_phase
    gallery(@vid, repair: true)
    copy!(write: true)
    editable!
    copy!
    gallery(@vid)
    editable!
    if mode != @mode
      patch_listing("appStoreVersions", @vid, "releaseType" => mode)
      @mode = mode
      editable!
    end
    phase!(true) if @phase || @repair_phase || production
  end

  def build!
    number = @source.fetch("build_number")
    check(number.match?(/\A[1-9]\d*\z/) && number.to_i > 459 && @source["channel"] == "candidate")
    intended = @source.fetch("apple_build")
    check(intended.match?(/\A[\w-]+\z/))
    train = get("builds/#{intended}/preReleaseVersion")
    row = only(all("builds?filter[app]=#{APP}&filter[preReleaseVersion.platform]=IOS&filter[preReleaseVersion.version]=#{@version}&filter[version]=#{number}&include=app,preReleaseVersion"))
    bid = id(row, "builds")
    check(bid == @source.fetch("apple_build") && link(row, "app") == ref("apps", APP))
    check(link(row, "preReleaseVersion") == ref("preReleaseVersions", id(train, "preReleaseVersions")) &&
          attrs(train)["platform"] == "IOS" && attrs(train)["version"] == @version)
    a = attrs(row)
    check(bid == @source.fetch("apple_build") && a["version"] == number && a["expired"] == false &&
          a["processingState"] == "VALID" && a["buildAudienceType"] == "APP_STORE_ELIGIBLE" &&
          a["usesNonExemptEncryption"] == false && Time.iso8601(a.fetch("expirationDate")) > Time.now &&
          Time.iso8601(a.fetch("uploadedDate")).to_i.between?(Time.iso8601(@source["upload_start"]).to_i,
                                                              Time.iso8601(@source["upload_end"]).to_i))
    ref("builds", bid)
  end

  def current_phase
    path = "appStoreVersions/#{@vid}/relationships/appStoreVersionPhasedRelease"
    rel = get(path)
    return nil if rel.nil?

    pid = id(rel, "appStoreVersionPhasedReleases")
    row = get("appStoreVersions/#{@vid}/appStoreVersionPhasedRelease")
    check(id(row, "appStoreVersionPhasedReleases") == pid && attrs(row)["phasedReleaseState"] == "INACTIVE" &&
          !attrs(row)["startDate"] && get(path) == rel)
    pid
  end

  def phase!(create_missing = false)
    check(current_phase == @phase)
    if @phase.nil? && create_missing
      created = create("appStoreVersionPhasedReleases", { "phasedReleaseState" => "INACTIVE" },
                       "appStoreVersion" => ref("appStoreVersions", @vid)) do
        editable! { check(current_phase.nil?) }
      end
      @phase = id(created, "appStoreVersionPhasedReleases")
      @repair_phase = false
      check(current_phase == @phase)
    end
    check(@phase)
  end

  def readiness!(version = @vid)
    app = get("apps/#{APP}")
    rights = ENV.fetch("IOS_CONTENT_RIGHTS")
    check(id(app, "apps") == APP && attrs(app)["bundleId"] == "codes.julian.cantinarr" &&
          %w[DOES_NOT_USE_THIRD_PARTY_CONTENT USES_THIRD_PARTY_CONTENT].include?(rights) &&
          attrs(app)["contentRightsDeclaration"] == rights)
    app_info!
    check(attrs(get("appInfos/#{@info}/ageRatingDeclaration"))["parentalControls"] == false)
    detail = get("appStoreVersions/#{version}/appStoreReviewDetail")&.fetch("attributes")
    check(detail && detail["demoAccountRequired"] == true)
    fields = %w[contactFirstName contactLastName contactPhone contactEmail demoAccountName demoAccountPassword notes]
    check(fields.all? { |key| detail[key].is_a?(String) && detail[key].match?(/[^[:space:]]/) })
    check(Digest::SHA256.hexdigest(detail["notes"]) == ENV.fetch("IOS_REVIEW_NOTES_SHA256"))
  end

  def item!(states)
    row = only(all("reviewSubmissions/#{@review}/items?include=appStoreVersion"))
    check(id(row, "reviewSubmissionItems") == @item && states.include?(attrs(row)["state"]) &&
          link(row, "appStoreVersion") == ref("appStoreVersions", @vid))
  end

  def final!(approved: false)
    copy!
    gallery(@vid)
    readiness!
    @guard.call
    copy_links!
    r = reviews!
    if @review
      if approved
        check(attrs(r)["state"] == "COMPLETE" && attrs(r)["submittedDate"] == @date)
        item!(["APPROVED"])
      else
        check(attrs(r)["state"] == "READY_FOR_REVIEW" && !attrs(r)["submittedDate"])
        if @item
          item!(["READY_FOR_REVIEW"])
        else
          check(all("reviewSubmissions/#{@review}/items?include=appStoreVersion").empty?)
        end
      end
    end
    phase!
    a = version!(approved ? ["PENDING_DEVELOPER_RELEASE"] : EDIT)
    check(a["usesIdfa"] == false)
    check(get("appStoreVersions/#{@vid}/relationships/build") == build!)
  end

  def checkpoint(name, data)
    Dir.mkdir(name) unless Dir.exist?(name)
    File.write("#{name}/release.json", JSON.generate(data))
    data
  end

  def prepare(mode)
    check(ENV.fetch("IOS_REVIEW_NOTES_SHA256").match?(/\A[0-9a-f]{64}\z/) &&
          %w[DOES_NOT_USE_THIRD_PARTY_CONTENT USES_THIRD_PARTY_CONTENT].include?(ENV.fetch("IOS_CONTENT_RIGHTS")))
    target = build!
    listing(mode, production: true)
    readiness!
    attached = get("appStoreVersions/#{@vid}/relationships/build")
    if attached.nil?
      patch_listing("appStoreVersions", @vid, {}, "build" => target)
    end
    check(get("appStoreVersions/#{@vid}/relationships/build") == target)
    phase!(true)
    draft = create("reviewSubmissions", { "platform" => "IOS" }, "app" => ref("apps", APP)) { final! }
    @review = id(draft, "reviewSubmissions")
    item = create("reviewSubmissionItems", {}, "reviewSubmission" => ref("reviewSubmissions", @review),
                  "appStoreVersion" => ref("appStoreVersions", @vid)) { final! }
    @item = id(item, "reviewSubmissionItems")
    final!
    checkpoint("intent", { "source" => @source, "mode" => @mode, "version" => @vid, "review" => @review,
                           "item" => @item, "phase" => @phase, "info" => @info, "intent" => Time.now.utc.iso8601,
                           "content" => Digest::SHA256.hexdigest(JSON.generate(content)) })
  end

  def restore(plan)
    check(plan.fetch("source") == @source && plan["content"] == Digest::SHA256.hexdigest(JSON.generate(content)))
    @vid, @review, @item, @phase, @mode, @info = %w[version review item phase mode info].map { |k| check(plan.fetch(k)) }
    @date = plan["submittedDate"]
  end

  def direct_review!
    r = get("reviewSubmissions/#{@review}?include=app")
    check(id(r, "reviewSubmissions") == @review && link(r, "app") == ref("apps", APP) && attrs(r)["platform"] == "IOS")
    r
  end

  def status(plan)
    @vid, @review, @item = %w[version review item].map { |k| plan.fetch(k) }
    r = direct_review!
    item!(%w[READY_FOR_REVIEW ACCEPTED APPROVED REJECTED])
    v = get("appStoreVersions/#{@vid}?include=app")
    check(id(v, "appStoreVersions") == @vid && link(v, "app") == ref("apps", APP) &&
          attrs(v)["versionString"] == @version && attrs(v)["platform"] == "IOS" &&
          get("appStoreVersions/#{@vid}/relationships/build") == ref("builds", @source.fetch("apple_build")))
    check(!plan["submittedDate"] || attrs(r)["submittedDate"] == plan["submittedDate"])
    { "review" => @review, "version" => @version, "state" => attrs(r)["state"], "item" => @item,
      "build" => @source.fetch("build_number"), "appleBuild" => @source.fetch("apple_build"),
      "submittedDate" => attrs(r)["submittedDate"], "store" => attrs(v)["appVersionState"], "mode" => attrs(v)["releaseType"] }
  end

  def submit(plan)
    restore(plan)
    check(!@date)
    observed = status(plan)
    # A retry can return our existing receipt, never create one from status.
    # An empty directory means the earlier attempt was not reconciled.
    if Dir.exist?("submitted")
      check(File.file?("submitted/release.json"))
      receipt = JSON.parse(File.read("submitted/release.json"))
      check(receipt.except("attemptedAt", "state", "submittedDate") == plan)
      confirmed!(receipt)
      check(REVIEW.include?(observed["state"]) && observed["submittedDate"] == receipt["submittedDate"] &&
            observed["mode"] == @mode && attrs(reviews!)["submittedDate"] == receipt["submittedDate"])
      copy!
      gallery(@vid)
      return receipt
    end
    check(observed["mode"] == @mode && observed["state"] == "READY_FOR_REVIEW" && !observed["submittedDate"])
    attempted = nil
    begin
      response = patch("reviewSubmissions", @review, { "submitted" => true }) do
        final!
        draft = attrs(direct_review!)
        check(draft["state"] == "READY_FOR_REVIEW" && !draft["submittedDate"])
        Dir.mkdir("submitted")
        attempted = Time.now.utc.iso8601
      end
    rescue StandardError => error
      # Only reconcile a lost transport response, never a guard failure or
      # explicit rejection (another actor may have won a submission race).
      raise unless attempted && (error.is_a?(IOError) || error.is_a?(Timeout::Error) ||
        (defined?(Faraday::TimeoutError) && error.is_a?(Faraday::TimeoutError)) ||
        (defined?(Faraday::ConnectionFailed) && error.is_a?(Faraday::ConnectionFailed)))
    end
    check(!response || id(response, "reviewSubmissions") == @review)
    copy!
    gallery(@vid)
    copy_links!
    result = status(plan)
    check(result["mode"] == @mode && attrs(reviews!).slice("state", "submittedDate") == result.slice("state", "submittedDate"))
    receipt = plan.merge(result.slice("submittedDate", "state"), "attemptedAt" => attempted)
    confirmed!(receipt)
    checkpoint("submitted", receipt)
  end

  def confirmed!(receipt)
    check(REVIEW.include?(receipt["state"]) && receipt["attemptedAt"] && receipt["submittedDate"])
    submitted = Time.iso8601(receipt["submittedDate"])
    check(Time.iso8601(receipt["attemptedAt"]).between?(Time.iso8601(receipt.fetch("intent")), submitted) &&
          submitted <= Time.now + 60)
  end

  def coordinate(plan)
    restore(plan)
    confirmed!(plan)
    check(@mode == "MANUAL" && @date && status(plan)["state"] == "COMPLETE")
    final!(approved: true)
    checkpoint("intent", plan.merge("releaseIntent" => Time.now.utc.iso8601))
  end

  def release(plan)
    restore(plan)
    confirmed!(plan)
    check(@mode == "MANUAL" && @date && plan.fetch("releaseIntent") && status(plan)["state"] == "COMPLETE")
    create("appStoreVersionReleaseRequests", {}, "appStoreVersion" => ref("appStoreVersions", @vid)) do
      final!(approved: true)
      check(JSON.parse(File.read("intent/release.json")) == plan)
      File.open("intent/.release-attempt", "wx") {}
    end
  end
end
