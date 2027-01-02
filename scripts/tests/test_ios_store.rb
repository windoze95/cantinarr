require "minitest/autorun"
require "tmpdir"
require "fileutils"
require_relative "../../app/ios/fastlane/store_release"

# Only the presigned byte PUT bypasses the injected Spaceship JSON boundary.
module Spaceship
  class ConnectAPI
    module FileUploader
      class << self
        attr_accessor :client
      end
    end
  end
end

class IOSStoreTest < Minitest::Test
  ROOT = File.expand_path("../../app/ios/fastlane", __dir__)
  APP = "apps/6744379934"
  VERSION = "appStoreVersions/v"
  ITEMS = "reviewSubmissions/r/items?include=appStoreVersion"
  INFOS = "appInfos/info/appInfoLocalizations"
  REVIEW_DETAIL = "#{VERSION}/appStoreReviewDetail"
  LIVE_REVIEW_DETAIL = "appStoreVersions/old/appStoreReviewDetail"
  BUILD = "builds?filter[app]=6744379934&filter[preReleaseVersion.platform]=IOS&filter[preReleaseVersion.version]=2.0.0&filter[version]=600&include=app,preReleaseVersion"
  Response = Struct.new(:body)
  Failure = StoreRelease::Unsafe

  # Serialize the exact payload at the Spaceship boundary and apply its effects.
  def get(url)
    path = url.sub(%r{\A(?:https://api.appstoreconnect.apple.com/)?v1/}, "")
    @on_read&.call(path)
    data = @db.fetch(path)
    body = { "data" => data }
    body["meta"] = { "paging" => { "total" => data.size } } if data.is_a?(Array)
    Response.new(JSON.parse(JSON.generate(@pages.fetch(path, body))))
  end

  %i[patch post delete].each do |method|
    define_method(method) do |url, body = nil|
      path = url.delete_prefix("v1/")
      data = JSON.parse(JSON.generate(body))&.fetch("data")
      @writes << [method, path, data]
      Response.new({ "data" => apply(method, path, data) })
    end
  end

  def apply(method, path, data)
    case path
    when "appStoreVersions"
      @versions << @version
      @version
    when "reviewSubmissions"
      @review = data.merge("id" => "r")
      @review["attributes"]["state"] = "READY_FOR_REVIEW"
      @reviews << @review
      @db["reviewSubmissions/r?include=app"] = @review
    when "reviewSubmissionItems"
      @review["relationships"]["appStoreVersionForReview"] = data["relationships"]["appStoreVersion"]
      @item = data.merge("id" => "i", "attributes" => { "state" => "READY_FOR_REVIEW" })
      @db[ITEMS] << @item
      @item
    when "reviewSubmissions/r"
      raise unless data.fetch("attributes") == { "submitted" => true }
      @review["attributes"].merge!("state" => "WAITING_FOR_REVIEW", "submittedDate" => Time.now.utc.iso8601)
      @after_submit&.call
      raise IOError if @lost
      @review
    when "appStoreVersionReleaseRequests"
      raise IOError if @lost
      data
    when /relationships\/appScreenshots/
      @db[path] = data
      nil
    when "appScreenshots"
      raise IOError if @failed_upload
      raise "Unexpected upload" unless @missing
      op = { "method" => "PUT", "url" => "https://upload.invalid/test", "requestHeaders" => [],
             "offset" => 0, "length" => data["attributes"]["fileSize"] }
      data.merge("id" => "replacement", "attributes" => data["attributes"].merge("uploadOperations" => [op]))
    when "appScreenshots/replacement"
      raise unless data.fetch("attributes") == { "uploaded" => true, "sourceFileChecksum" => Digest::MD5.hexdigest(@bytes) }
      @committed_at = @elapsed
      @missing
    else
      raise unless method == :patch
      if data["relationships"]
        @db[@attachment] = data["relationships"].fetch("build").fetch("data")
      else
        if path.include?("Localizations/") && @simulate_reset
          @version["attributes"]["releaseType"] = "AFTER_APPROVAL"
        end
        @db.fetch(path)["attributes"].merge!(data.fetch("attributes"))
      end
      @db[path]
    end
  end

  def row(type, id, attributes = {}, links = {})
    @store.ref(type, id).merge("attributes" => attributes, "relationships" => links.transform_values { |v| { "data" => v } })
  end

  def setup
    @env = ENV.to_h
    ENV["IOS_CONTENT_RIGHTS"] = "USES_THIRD_PARTY_CONTENT"
    ENV["IOS_REVIEW_NOTES_SHA256"] = Digest::SHA256.hexdigest("Étape de test\n")
    @root = Dir.mktmpdir
    FileUtils.cp_r("#{ROOT}/metadata", @root)
    FileUtils.cp("#{ROOT}/screenshot_gallery.txt", @root)
    FileUtils.ln_s("#{ROOT}/screenshots", @root)
    @notes = "#{@root}/metadata/en-US/release_notes.txt"
    File.write(@notes, "Cantinarr 2.0.0\n\nNew copy")
    @source = { "version" => "2.0.0", "build_number" => "600", "channel" => "candidate", "apple_build" => "b",
                "upload_start" => "2026-01-01T00:00:00Z", "upload_end" => "2026-01-01T00:01:00Z" }
    @cwd = Dir.pwd
    Dir.chdir(@root)
    @writes, @pages, @elapsed = [], {}, 0
    @store = store
    @db = {}
    @app = @store.ref("apps", "6744379934")
    @version = row("appStoreVersions", "v", { "platform" => "IOS", "versionString" => "2.0.0",
      "reviewType" => "APP_STORE", "appVersionState" => "PREPARE_FOR_SUBMISSION", "releaseType" => "AFTER_APPROVAL",
      "copyright" => @store.content[2], "usesIdfa" => false }, "app" => @app)
    @db[VERSION] = @db["#{VERSION}?include=app"] = @version
    @versions = @db["#{APP}/appStoreVersions?filter[platform]=IOS"] = [@version,
      row("appStoreVersions", "old", "platform" => "IOS", "versionString" => "1.9.0", "appVersionState" => "READY_FOR_DISTRIBUTION")]
    @reviews = @db["#{APP}/reviewSubmissions?filter[platform]=IOS&include=appStoreVersionForReview"] = []
    @db[ITEMS] = []
    @db[APP] = row("apps", "6744379934", "bundleId" => "codes.julian.cantinarr", "contentRightsDeclaration" => ENV["IOS_CONTENT_RIGHTS"])
    @db["#{APP}/appInfos?include=primaryCategory,secondaryCategory"] = [row("appInfos", "info", { "state" => "PREPARE_FOR_SUBMISSION" },
      "primaryCategory" => @store.ref("appCategories", "ENTERTAINMENT"), "secondaryCategory" => @store.ref("appCategories", "UTILITIES"))]
    @db["appInfos/info/ageRatingDeclaration"] = row("ageRatingDeclarations", "age", "parentalControls" => false)
    @review_detail = { "contactPhone" => "555", "contactEmail" => "test", "contactFirstName" => "A",
      "contactLastName" => "B", "notes" => "Étape de test\n", "demoAccountRequired" => true,
      "demoAccountName" => "synthetic-reviewer", "demoAccountPassword" => "synthetic-fixture" }
    @db[REVIEW_DETAIL] = row("appStoreReviewDetails", "details", @review_detail)
    @db[LIVE_REVIEW_DETAIL] = row("appStoreReviewDetails", "old-details", @review_detail.dup)
    @info = row("appInfoLocalizations", "l", @store.content[0].merge("locale" => "en-US"))
    @copy = row("appStoreVersionLocalizations", "c", @store.content[1].merge("locale" => "en-US"))
    @db[INFOS] = [@db["appInfoLocalizations/l"] = @info]
    @db["#{VERSION}/appStoreVersionLocalizations"] = [@db["appStoreVersionLocalizations/c"] = @copy]
    @db["appStoreVersions/old/appStoreVersionLocalizations"] = [@db["appStoreVersionLocalizations/old"] =
      row("appStoreVersionLocalizations", "old", "locale" => "en-US", "whatsNew" => "Old copy")]
    @attachment = "#{VERSION}/relationships/build"
    @phase = "#{VERSION}/relationships/appStoreVersionPhasedRelease"
    @db[@phase] = @db[@attachment] = nil
    @build = row("builds", "b", "version" => "600", "uploadedDate" => @source["upload_start"], "expired" => false,
                 "expirationDate" => "2099-01-01T00:00:00Z", "usesNonExemptEncryption" => false,
                 "processingState" => "VALID", "buildAudienceType" => "APP_STORE_ELIGIBLE")
    @db[BUILD] = [@build]
    @db["builds/b/preReleaseVersion"] = row("preReleaseVersions", "t", "version" => "2.0.0", "platform" => "IOS")
    @build["relationships"] = { "app" => { "data" => @app }, "preReleaseVersion" => { "data" => @store.ref("preReleaseVersions", "t") } }
    @sets = "appStoreVersionLocalizations/c/appScreenshotSets"
    @db[@sets] = @store.originals.each_with_index.map do |(display, shots), i|
      list = shots.map do |asset|
        row("appScreenshots", asset["fileName"], asset.merge("imageAsset" => asset.slice("width", "height"),
          "assetDeliveryState" => { "state" => "COMPLETE" }))
      end
      @db[ordered(i)] = list.map { |r| r.slice("type", "id") }
      @db[direct(i)] = list.reverse
      row("appScreenshotSets", "s#{i}", "screenshotDisplayType" => display)
    end
    @db["appStoreVersionLocalizations/old/appScreenshotSets"] = @db[@sets]
  end

  def direct(i) = "appScreenshotSets/s#{i}/appScreenshots"
  def ordered(i) = "appScreenshotSets/s#{i}/relationships/appScreenshots"
  def store(source = @source) = StoreRelease.new(self, source, @root, -> {}, pause: ->(n) { @elapsed += n })

  def teardown
    Spaceship::ConnectAPI::FileUploader.client = nil
    ENV.replace(@env)
    Dir.chdir(@cwd)
    FileUtils.remove_entry(@root)
  end

  def live_history_row(version)
    row("appStoreVersions", "live-#{version}", "platform" => "IOS", "versionString" => version,
        "appVersionState" => "READY_FOR_DISTRIBUTION")
  end

  def test_listing_uses_newest_numeric_predecessor_from_out_of_order_history
    @versions.delete(@version)
    @versions.first["attributes"]["versionString"] = "1.10.0"
    @versions.concat(%w[1.4.2 1.9.0 1.0.0 1.8.0 1.2.0].map { |version| live_history_row(version) })
    @versions.rotate!
    previous = @db["appStoreVersionLocalizations/old"]["attributes"]
    previous["whatsNew"] = "Cantinarr 1.10.0\n\nNew copy"
    assert_stopped_without_writes { store(@source.except("apple_build")).listing }

    previous["whatsNew"] = "Cantinarr 1.10.0\n\nOld copy"
    store(@source.except("apple_build")).listing
    assert_equal [[:post, "appStoreVersions"]], @writes.map { |method, path,| [method, path] }
  end

  def test_listing_rejects_malformed_history_without_writes
    @versions.delete(@version)
    @versions.first["attributes"]["versionString"] = "1.9.0.rc1"
    assert_stopped_without_writes { store(@source.except("apple_build")).listing }
  end

  def test_listing_rejects_ambiguous_newest_numeric_version_without_writes
    @versions.delete(@version)
    @versions << live_history_row("1.9")
    assert_stopped_without_writes { store(@source.except("apple_build")).listing }
  end

  def test_listing_target_must_be_strictly_newer_than_predecessor
    @versions.delete(@version)
    @versions.first["attributes"]["versionString"] = "2.0"
    assert_stopped_without_writes { store(@source.except("apple_build")).listing }
  end

  def test_expiration_during_inherited_gallery_blocks_version_creation
    @versions.shift
    @on_read = lambda do |path|
      @build["attributes"]["expired"] = true if path == "appStoreVersionLocalizations/old/appScreenshotSets"
    end
    assert_raises(Failure) { store.prepare("AFTER_APPROVAL") }
    assert @build["attributes"]["expired"]
    assert_empty @writes.map { |method, path,| [method, path] }
  end

  def test_full_rollout_submits_automatically_without_configuring_a_phase
    plan = store.prepare("AFTER_APPROVAL")
    receipt = store.submit(plan)
    assert_equal "FULL", receipt["rollout"]
    assert_equal "AFTER_APPROVAL", receipt["mode"]
    assert_equal "WAITING_FOR_REVIEW", receipt["state"]
    assert_equal %w[appStoreVersions/v reviewSubmissions reviewSubmissionItems reviewSubmissions/r],
                 @writes.map { |_, path,| path }
    assert_nil @db[@phase]
  end

  def test_full_rollout_manually_releases_without_configuring_a_phase
    intent = store.coordinate(approved)
    assert_equal "MANUAL", intent["mode"]
    assert_equal "FULL", intent["rollout"]
    store.release(intent)
    assert_nil @db[@phase]
    assert_equal [[:post, "appStoreVersionReleaseRequests"]], @writes.map { |method, path,| [method, path] }
  end

  def test_inactive_phase_blocks_listing_and_prepare_before_any_edit
    link_phase("existing")
    @copy["attributes"]["whatsNew"] = "Old copy"
    @db[ordered(2)].reverse!
    assert_stopped_without_writes { store(@source.except("apple_build")).listing }
    assert_stopped_without_writes { store.prepare("MANUAL") }
    assert_equal "existing", @db[@phase]["id"]
  end

  def test_new_version_must_prove_full_rollout_before_further_writes
    @versions.delete(@version)
    @on_read = ->(path) { link_phase("new") if path == @phase }
    assert_raises(Failure) { store.prepare("AFTER_APPROVAL") }
    assert_equal [[:post, "appStoreVersions"]], @writes.map { |method, path,| [method, path] }
    refute File.exist?("intent/release.json")
  end

  def test_reviewer_demo_required_and_valid_before_production_writes
    @copy["attributes"]["whatsNew"] = "Old copy"
    plan = store.prepare("AFTER_APPROVAL")
    assert_equal "AFTER_APPROVAL", plan["mode"]
    assert_equal %w[appStoreVersionLocalizations/c appStoreVersions/v
      reviewSubmissions reviewSubmissionItems], @writes.map { |_, path,| path }
  end

  def test_reviewer_demo_disabled_blocks_existing_version_before_gallery_and_copy
    @review_detail["demoAccountRequired"] = false
    @db[ordered(2)].reverse!
    @copy["attributes"]["whatsNew"] = "Old copy"
    assert_stopped_without_writes { store.prepare("MANUAL") }
  end

  def test_reviewer_demo_disabled_on_live_predecessor_blocks_version_creation
    @versions.shift
    @db[LIVE_REVIEW_DETAIL]["attributes"]["demoAccountRequired"] = false
    assert_stopped_without_writes { store.prepare("AFTER_APPROVAL") }
  end

  def test_reviewer_demo_invalid_on_new_target_allows_only_unavoidable_creation
    @versions.shift
    @review_detail["demoAccountRequired"] = false
    @copy["attributes"]["whatsNew"] = "Old copy"
    assert_raises(Failure) { store.prepare("AFTER_APPROVAL") }
    assert_equal [[:post, "appStoreVersions"]], @writes.map { |method, path,| [method, path] }
    refute File.exist?("intent/release.json")
  end

  def test_reviewer_demo_fields_fail_closed_without_exposing_values
    fields = {
      "demoAccountRequired" => [nil, false, "true", 1],
      "demoAccountName" => [nil, "", " \t\u00a0\n", 123],
      "demoAccountPassword" => [nil, "", "\r\n\u2003", ["synthetic-value"]]
    }
    @copy["attributes"]["whatsNew"] = "Old copy"
    fields.each do |key, invalid|
      valid = @review_detail.fetch(key)
      invalid.each do |value|
        value.nil? ? @review_detail.delete(key) : @review_detail[key] = value
        error = assert_raises(Failure) { store.prepare("AFTER_APPROVAL") }
        assert_equal "Inconsistent App Store evidence", error.message
        assert_empty @writes
      end
      @review_detail[key] = valid
    end
  end

  def test_standing_readiness_drift_blocks_existing_and_new_production_writes
    @copy["attributes"]["whatsNew"] = "Old copy"
    [REVIEW_DETAIL, LIVE_REVIEW_DETAIL].each do |path|
      @versions.delete(@version) if path == LIVE_REVIEW_DETAIL
      detail = @db[path]["attributes"]
      app = @db[APP]
      age = @db["appInfos/info/ageRatingDeclaration"]["attributes"]
      invalid_fields = %w[contactFirstName contactLastName contactPhone contactEmail].map { |key| [detail, key, " \t"] }
      invalid_fields.concat([
        [detail, "notes", detail["notes"].chomp], [app, "id", "other"],
        [app["attributes"], "bundleId", "invalid.example"], [app["attributes"], "contentRightsDeclaration", "OTHER"],
        [age, "parentalControls", true]
      ])
      invalid_fields.each do |record, key, invalid|
        original = record[key]
        record[key] = invalid
        assert_stopped_without_writes { store.prepare("AFTER_APPROVAL") }
        record[key] = original
      end
    end
  end

  def test_reviewer_demo_rechecked_after_copy_read_and_before_submission
    @copy["attributes"]["whatsNew"] = "Old copy"
    @on_read = lambda do |path|
      @review_detail["demoAccountPassword"] = " \n" if path == "appStoreVersionLocalizations/c"
    end
    assert_stopped_without_writes { store.prepare("AFTER_APPROVAL") }

    @on_read = nil
    @review_detail["demoAccountPassword"] = "synthetic-fixture"
    plan = store.prepare("AFTER_APPROVAL")
    @writes.clear
    @review_detail.delete("demoAccountName")
    assert_stopped_without_writes { store.submit(plan) }
    refute File.exist?("submitted/release.json")
  end

  def test_standalone_listing_does_not_read_production_readiness
    ENV.delete("IOS_REVIEW_NOTES_SHA256")
    ENV.delete("IOS_CONTENT_RIGHTS")
    @copy["attributes"]["whatsNew"] = "Old copy"
    @on_read = lambda do |path|
      flunk "Listing read production readiness" if [APP, REVIEW_DETAIL, LIVE_REVIEW_DETAIL, BUILD].include?(path)
    end
    store(@source.except("apple_build", "build_number")).listing
    assert_equal [[:patch, "appStoreVersionLocalizations/c"]], @writes.map { |method, path,| [method, path] }
  end

  def test_version_creation_with_eligible_build_and_without_build_for_listing
    [false, true].each do |production|
      @versions.delete(@version)
      @writes.clear
      if production
        store.prepare("AFTER_APPROVAL")
      else
        @on_read = ->(path) { flunk "Listing requested a build" if path == BUILD }
        store(@source.except("apple_build", "build_number")).listing
        @on_read = nil
      end
      assert_equal [:post, "appStoreVersions", { "type" => "appStoreVersions",
        "attributes" => { "platform" => "IOS", "versionString" => "2.0.0", "releaseType" => "AFTER_APPROVAL" },
        "relationships" => { "app" => { "data" => @app } } }], @writes.first
      assert_equal 1, @writes.count { |method, path,| method == :post && path == "appStoreVersions" }
    end
  end

  %i[listing production].product(%i[info version]).each do |caller, target|
    define_method("test_relinked_#{target}_blocks_stale_patch_for_#{caller}") do
      record, parent, field = target == :info ? [@info, INFOS, "name"] :
        [@copy, "#{VERSION}/appStoreVersionLocalizations", "whatsNew"]
      path = "#{record['type']}/#{record['id']}"
      replacement = record.merge("id" => "new", "attributes" => record["attributes"].dup)
      @db["#{record['type']}/new"] = replacement
      @db["appStoreVersionLocalizations/new/appScreenshotSets"] = @db[@sets]
      record["attributes"][field] = "Old copy"
      @on_read = ->(key) { @db[parent] = [replacement] if key == path }
      stopped = begin
        caller == :production ? store.prepare("AFTER_APPROVAL") : store(@source.except("apple_build")).listing
        false
      rescue Failure
        true
      end
      assert_same replacement, @db[parent].first
      assert_empty @writes.map { |method, key,| [method, key] }
      assert stopped
    end
  end

  def test_current_localizations_allow_only_the_intended_patches
    [false, true].each do |production|
      @writes.clear
      @info["attributes"]["name"] = @copy["attributes"]["whatsNew"] = "Old copy"
      production ? store.prepare("AFTER_APPROVAL") : store(@source.except("apple_build")).listing
      expected = [[@info, "name", @store.content[0]], [@copy, "whatsNew", @store.content[1]]].map do |record, key, values|
        [:patch, "#{record['type']}/#{record['id']}", record.slice("type", "id").merge("attributes" => values.slice(key))]
      end
      assert_equal expected, @writes.select { |_, path,| path.include?("Localizations/") }
      assert_equal expected, @writes.take(2)
      assert_nil @db[@phase]
    end
  end

  %w[WAITING_FOR_REVIEW IN_REVIEW COMPLETE].each do |state|
    define_method("test_unattempted_#{state.downcase}_cannot_grant_release_authority") do
      plan = store.prepare("MANUAL")
      original = File.read("intent/release.json")
      @writes.clear
      @review["attributes"].merge!("state" => state, "submittedDate" => Time.now.utc.iso8601)
      @version["attributes"]["appVersionState"] = state == "COMPLETE" ? "PENDING_DEVELOPER_RELEASE" : state
      @item["attributes"]["state"] = "APPROVED" if state == "COMPLETE"
      assert_equal state, store.status(plan)["state"]
      stopped = begin
        receipt = store.submit(plan)
        store.release(store.coordinate(receipt)) if state == "COMPLETE"
        false
      rescue Failure
        true
      end
      effects = [File.exist?("submitted/release.json"), original != File.read("intent/release.json"),
                 @writes.map { |method, path,| [method, path] }]
      assert_equal [false, false, []], effects, "receipt, release intent, serialized mutations"
      assert stopped
      observation = plan.merge(store.status(plan).slice("state", "submittedDate"))
      assert_raises(Failure) { store.coordinate(observation) }
      assert_equal original, File.read("intent/release.json")
    end
  end

  def test_lost_manual_submission_reuses_exact_receipt_then_releases_once
    plan = store.prepare("MANUAL")
    @writes.clear
    @lost = true
    receipt = store.submit(plan)
    @lost = false
    assert_equal receipt, store.submit(plan)
    @version["attributes"]["appVersionState"] = "PENDING_DEVELOPER_RELEASE"
    @review["attributes"]["state"] = "COMPLETE"
    @item["attributes"]["state"] = "APPROVED"
    intent = store.coordinate(receipt)
    store.release(intent)
    assert_raises(Errno::EEXIST) { store.release(intent) }
    assert_equal [
      [:patch, "reviewSubmissions/r", { "type" => "reviewSubmissions", "id" => "r", "attributes" => { "submitted" => true } }],
      [:post, "appStoreVersionReleaseRequests", { "type" => "appStoreVersionReleaseRequests",
        "relationships" => { "appStoreVersion" => { "data" => @store.ref("appStoreVersions", "v") } } }]
    ], @writes
  end

  def test_lost_submit_with_replaced_item_cannot_issue_receipt_or_repeat
    plan = store.prepare("MANUAL")
    @writes.clear
    @lost = true
    @after_submit = -> { @item["id"] = "other" }
    assert_raises(Failure) { store.submit(plan) }
    @item["id"] = "i"
    assert_raises(Failure) { store.submit(plan) }
    assert_equal "WAITING_FOR_REVIEW", store.status(plan)["state"]
    refute File.exist?("submitted/release.json")
    assert_equal [[:patch, "reviewSubmissions/r"]], @writes.map { |method, path,| [method, path] }
  end

  def test_rejected_submit_cannot_claim_a_concurrent_transition
    plan = store.prepare("MANUAL")
    @writes.clear
    @after_submit = -> { raise Failure }
    assert_raises(Failure) { store.submit(plan) }
    refute File.exist?("submitted/release.json")
    assert_equal 1, @writes.size
  end

  def test_same_draft_submitted_during_final_build_read_stops_before_patch
    plan = store.prepare("MANUAL")
    @writes.clear
    @on_read = lambda do |path|
      next unless path == BUILD
      @review["attributes"].merge!("state" => "IN_REVIEW", "submittedDate" => Time.now.utc.iso8601)
    end
    assert_raises(Failure) { store.submit(plan) }
    assert_empty @writes
    refute File.exist?("submitted/release.json")
  end

  def test_gallery_parent_replaced_during_source_guard_blocks_reorder
    @db[ordered(2)].reverse!
    guard = lambda do
      next if @elapsed.zero?
      @db["#{VERSION}/appStoreVersionLocalizations"] = [@copy.merge("id" => "other")]
      @db["appStoreVersionLocalizations/other/appScreenshotSets"] = @db[@sets]
    end
    client = StoreRelease.new(self, @source, @root, guard, pause: ->(seconds) { @elapsed += seconds })
    assert_raises(Failure) { client.listing }
    assert_empty @writes
  end

  def link_phase(key)
    @db[@phase] = @store.ref("appStoreVersionPhasedReleases", key)
    @db["#{VERSION}/appStoreVersionPhasedRelease"] =
      row("appStoreVersionPhasedReleases", key, "phasedReleaseState" => "INACTIVE")
  end

  def assert_stopped_without_writes
    stopped = begin
      yield
      false
    rescue Failure
      true
    end
    assert_empty @writes.map { |method, path,| [method, path] }
    assert stopped
  end

  %i[listing production].each do |caller|
    define_method("test_#{caller}_rejects_phase_added_before_copy_patch") do
      @copy["attributes"]["whatsNew"] = "Old copy"
      @on_read = lambda do |path|
        next unless path == "appStoreVersionLocalizations/c"
        @on_read = nil
        link_phase("other")
      end
      assert_stopped_without_writes do
        caller == :production ? store.prepare("AFTER_APPROVAL") : store(@source.except("apple_build")).listing
      end
      assert_equal "other", @db[@phase]["id"]
      assert_equal "Old copy", @copy["attributes"]["whatsNew"]
    end
  end

  def test_phase_added_between_edits_is_preserved
    @info["attributes"]["name"] = @copy["attributes"]["whatsNew"] = "Old copy"
    @on_read = ->(path) { link_phase("other") if path == "appStoreVersionLocalizations/c" }
    assert_raises(Failure) { store(@source.except("apple_build")).listing }
    assert_equal [[:patch, "appInfoLocalizations/l"]], @writes.map { |m, path,| [m, path] }
    assert_equal "other", @db[@phase]["id"]
  end

  def test_both_callers_stop_on_intervening_hold_even_if_a_patch_would_reset_it
    @simulate_reset = true
    [false, true].product([false, true]).each do |production, changed|
      @version["attributes"]["releaseType"] = "AFTER_APPROVAL"
      @copy["attributes"]["whatsNew"] = changed ? "Old copy" : @store.content[1]["whatsNew"]
      @on_read = ->(p) { @version["attributes"]["releaseType"] = "MANUAL" if p == INFOS }
      assert_raises(Failure) { production ? store.prepare("AFTER_APPROVAL") : store(@source.except("apple_build")).listing }
      assert_empty @writes
    end
  end

  def test_scheduled_hold_in_version_list_blocks_both_timings
    @versions[0] = @version.merge("attributes" => @version["attributes"].merge("earliestReleaseDate" => "2099-01-01T00:00:00Z"))
    @copy["attributes"]["whatsNew"] = "Old copy"
    assert_stopped_without_writes { store.listing }
    assert_stopped_without_writes { store.prepare("MANUAL") }
  end

  def test_missing_or_ambiguous_phase_linkage_blocks_edits
    @copy["attributes"]["whatsNew"] = "Old copy"
    [nil, {}, { "data" => false }, { "data" => [] }, { "data" => {} },
     { "data" => nil, "errors" => [{ "status" => "404" }] }].each do |body|
      @pages[@phase] = body
      assert_stopped_without_writes { store.listing }
      assert_stopped_without_writes { store.prepare("AFTER_APPROVAL") }
    end
    @on_read = ->(path) { raise IOError if path == @phase }
    assert_raises(IOError) { store.prepare("MANUAL") }
    assert_empty @writes
  end

  def phase_links(version)
    url = "https://api.appstoreconnect.apple.com/v1/appStoreVersions/#{version}"
    { "self" => "#{url}/relationships/appStoreVersionPhasedRelease", "related" => "#{url}/appStoreVersionPhasedRelease" }
  end

  def test_stale_or_malformed_phase_links_block_submission
    plan = store.prepare("AFTER_APPROVAL")
    @writes.clear
    link_phase("existing")
    current, stale = phase_links("v"), phase_links("old")
    [stale, current.merge("self" => stale["self"]), current.merge("related" => stale["related"]),
     { "self" => nil }, { "related" => false }, { "self" => current["related"] },
     { "related" => current["related"].sub("apple.com", "example.invalid") }, nil, []].each do |links|
      @pages[@phase] = { "data" => nil, "links" => links }
      assert_stopped_without_writes { store.submit(plan) }
      refute File.exist?("submitted")
    end
  end

  def test_matching_phase_links_allow_submission
    @pages[@phase] = { "data" => nil, "links" => phase_links("v") }
    plan = store.prepare("AFTER_APPROVAL")
    @writes.clear
    assert_equal "WAITING_FOR_REVIEW", store.submit(plan)["state"]
    assert_equal [[:patch, "reviewSubmissions/r"]], @writes.map { |method, path,| [method, path] }
  end

  def test_phase_added_at_final_build_read_blocks_submission
    plan = store.prepare("AFTER_APPROVAL")
    @writes.clear
    @on_read = ->(path) { link_phase("new") if path == BUILD }
    assert_stopped_without_writes { store.submit(plan) }
    refute Dir.exist?("submitted")
  end

  def test_phase_added_during_submit_cannot_issue_a_receipt_or_retry
    plan = store.prepare("AFTER_APPROVAL")
    @writes.clear
    @after_submit = -> { link_phase("new") }
    assert_raises(Failure) { store.submit(plan) }
    assert_raises(Failure) { store.submit(plan) }
    assert_equal "WAITING_FOR_REVIEW", store.status(plan)["state"]
    refute File.exist?("submitted/release.json")
    assert_equal [[:patch, "reviewSubmissions/r"]], @writes.map { |method, path,| [method, path] }
  end

  def test_submission_reconciles_lost_response_and_status_never_writes
    plan = store.prepare("AFTER_APPROVAL")
    @lost = true
    receipt = store.submit(plan)
    assert_equal "WAITING_FOR_REVIEW", receipt["state"]
    assert_equal receipt, store.submit(plan)
    assert_equal 1, @writes.count { |r| r[1] == "reviewSubmissions/r" }
    @writes.clear
    assert_equal receipt["submittedDate"], store.status(receipt)["submittedDate"]
    assert_raises(Failure) { store.coordinate(receipt) }
    assert_empty @writes
  end

  def approved
    receipt = store.submit(store.prepare("MANUAL"))
    @version["attributes"]["appVersionState"] = "PENDING_DEVELOPER_RELEASE"
    @review["attributes"]["state"] = "COMPLETE"
    @item["attributes"]["state"] = "APPROVED"
    @writes.clear
    receipt
  end

  def test_coordinated_exact_release_and_lost_response
    plan = store.coordinate(approved)
    @lost = true
    assert_raises(IOError) { store.release(plan) }
    assert_equal [[:post, "appStoreVersionReleaseRequests", { "type" => "appStoreVersionReleaseRequests",
      "relationships" => { "appStoreVersion" => { "data" => @store.ref("appStoreVersions", "v") } } }]], @writes
  end

  def test_both_coordinated_boundaries_require_current_eligibility_and_identity
    receipt = approved
    intent = store.coordinate(receipt)
    [[@build["attributes"], "expired", true], [@build["attributes"], "expirationDate", "2020-01-01T00:00:00Z"],
     [@build["attributes"], "processingState", "INVALID"], [@build["attributes"], "buildAudienceType", "INTERNAL_ONLY"],
     [@build, "id", "other"], [@db[@attachment], "id", "other"], [@version, "id", "other"],
     [@review, "id", "other"], [@item, "id", "other"],
     [@version["attributes"], "earliestReleaseDate", "2099-01-01T00:00:00Z"],
     [@review["attributes"], "submittedDate", "2020-01-01T00:00:00Z"],
     [@copy["attributes"], "whatsNew", "Different notes"]].each do |obj, key, value|
      old = obj[key]
      @on_read = ->(path) { obj[key] = value if path == INFOS }
      assert_raises(StandardError, key) { store.coordinate(receipt) }
      obj[key] = old
      assert_raises(StandardError, key) { store.release(intent) }
      obj[key] = old
      assert_empty @writes
    end
  end

  def test_legacy_phased_records_can_be_observed_but_cannot_authorize_writes
    receipt = approved
    intent = store.coordinate(receipt)
    legacy = intent.except("rollout").merge("phase" => "old")
    link_phase("old")
    assert_equal "COMPLETE", store.status(legacy)["state"]
    @db[@phase] = nil
    draft = legacy.except("submittedDate", "attemptedAt", "state", "releaseIntent")
    assert_stopped_without_writes { store.submit(draft) }
    assert_stopped_without_writes { store.coordinate(legacy) }
    assert_stopped_without_writes { store.release(legacy) }
    refute File.exist?("intent/.release-attempt")
  end

  def test_configured_phase_blocks_both_manual_release_boundaries
    receipt = approved
    intent = store.coordinate(receipt)
    original = File.read("intent/release.json")
    @on_read = ->(path) { link_phase("new") if path == BUILD }
    assert_stopped_without_writes { store.coordinate(receipt) }
    assert_stopped_without_writes { store.release(intent) }
    assert_equal original, File.read("intent/release.json")
    refute File.exist?("intent/.release-attempt")
  end

  def test_foreign_empty_draft_or_replacement_approval_never_adopted
    @reviews << row("reviewSubmissions", "foreign", "platform" => "IOS", "state" => "READY_FOR_REVIEW")
    assert_raises(Failure) { store.prepare("AFTER_APPROVAL") }
    assert_empty @writes
    @reviews.clear
    plan = store.prepare("MANUAL")
    @writes.clear
    @reviews.replace([row("reviewSubmissions", "foreign", { "platform" => "IOS", "state" => "COMPLETE" },
                          "appStoreVersionForReview" => @store.ref("appStoreVersions", "v"))])
    @copy["attributes"]["whatsNew"] = "Different approved copy"
    assert_raises(Failure) { store.submit(plan) }
    assert_empty @writes
  end

  def test_gallery_noop_complete_pages_and_duplicate_or_incomplete_evidence
    rows = @db[@sets]
    next_url = "https://api.appstoreconnect.apple.com/v1/#{@sets}?cursor=2"
    @pages[@sets] = { "data" => rows.take(1), "links" => { "next" => next_url }, "meta" => { "paging" => { "total" => 3 } } }
    @db["#{@sets}?cursor=2"] = []
    @pages["#{@sets}?cursor=2"] = { "data" => rows.drop(1), "meta" => { "paging" => { "total" => 3 } } }
    store.listing
    @pages["#{@sets}?cursor=2"]["meta"]["paging"]["total"] = 4
    assert_raises(Failure) { store.listing }
    @pages.clear
    @db[ordered(1)].first["id"] = @db[direct(1)].last["id"] = @db[ordered(0)].first["id"]
    assert_raises(Failure) { store.listing }
    assert_raises(Failure) { store.prepare("MANUAL") }
    assert_empty @writes
  end

  def test_complete_order_lag_then_persistent_drift
    @db[ordered(1)].rotate!
    @on_read = ->(path) { @db[path].sort_by! { |r| r["id"] } if path == ordered(1) && @elapsed >= 83 }
    store.listing
    assert_operator @elapsed, :>, 83
    assert_empty @writes
    @on_read = nil
    expected = @db[ordered(2)].dup
    @db[ordered(2)].reverse!
    store.listing
    assert_equal [[:patch, ordered(2), expected]], @writes
  end

  %i[reorder delete reserve].each do |operation|
    define_method("test_prewrite_inventory_rejects_detached_set_before_#{operation}") do
      @db[ordered(3)] = @db[ordered(2)].dup
      @db[direct(3)] = @db[direct(2)].dup
      case operation
      when :reorder
        @db[ordered(2)].reverse!
      when :delete
        @db[direct(2)][0] = @db[direct(2)].first.merge("attributes" => @db[direct(2)].first["attributes"].merge("fileSize" => 1))
      when :reserve
        @db[ordered(2)].pop
        @db[direct(2)].shift
      end
      reads = 0
      @on_read = lambda do |path|
        next unless path == direct(2)
        reads += 1
        @db[@sets][2] = @db[@sets][2].merge("id" => "s3") if reads == 6
      end
      assert_stopped_without_writes { store(@source.except("apple_build")).listing }
      assert_equal 6, reads
      assert_equal "s3", @db[@sets][2]["id"]
    end
  end

  %i[put commit].each do |boundary|
    define_method("test_display_swap_after_reservation_blocks_#{boundary}") do
      Spaceship::ConnectAPI::FileUploader.client = self
      @missing = @db[direct(2)].shift.merge("id" => "replacement")
      @db[ordered(2)].pop
      @on_read = lambda do |path|
        next unless path == @sets && @writes.any? && (boundary == :put || @bytes)
        left, right = @db[@sets].last(2)
        left["attributes"], right["attributes"] = right["attributes"], left["attributes"]
        @on_read = nil
      end
      assert_raises(Failure) { store.listing }
      assert_equal [[:post, "appScreenshots"]], @writes.map { |m, path,| [m, path] }
      assert_equal boundary == :commit, !@bytes.nil?
    end
  end

  def test_set_removed_during_final_version_check_blocks_reorder
    @db[ordered(2)].reverse!
    @on_read = lambda do |path|
      @db[@sets].pop if @elapsed >= 100 && path == "#{VERSION}?include=app"
    end
    assert_stopped_without_writes { store(@source.except("apple_build")).listing }
    assert_equal 2, @db[@sets].size
  end

  def test_phase_added_during_final_gallery_membership_read_blocks_reorder
    @db[ordered(2)].reverse!
    checked_version = false
    @on_read = lambda do |path|
      checked_version = true if @elapsed >= 100 && path == "#{VERSION}?include=app"
      link_phase("new") if checked_version && path == @sets
    end
    assert_stopped_without_writes { store.listing }
    assert_equal "new", @db[@phase]["id"]
  end

  def test_partial_failure_and_unknown_processing_do_not_cause_bulk_retry
    @db[ordered(2)].pop
    @db[direct(2)].shift
    @failed_upload = true
    assert_raises(IOError) { store.listing }
    assert_equal ["appScreenshots"], @writes.map { |r| r[1] }
    @db[direct(0)].first["attributes"]["assetDeliveryState"]["state"] = "PROCESSING"
    assert_raises(Failure) { store.listing }
    assert_equal 1, @writes.size
  end

  def put(url, bytes, headers)
    assert_equal "https://upload.invalid/test", url
    assert_empty headers
    @bytes = bytes
    Struct.new(:status).new(200)
  end

  def test_targeted_repair_waits_for_post_upload_lag_without_resending
    Spaceship::ConnectAPI::FileUploader.client = self
    @missing = @db[direct(2)].shift.merge("id" => "replacement")
    @db[ordered(2)].pop
    @on_read = lambda do |path|
      next unless @committed_at && path == ordered(2) && @elapsed - @committed_at >= 83 && @db[path].size == 1
      @db[path] << @missing.slice("type", "id")
      @db[direct(2)] << @missing
    end
    store.listing
    assert_equal ["appScreenshots", "appScreenshots/replacement"], @writes.map { |r| r[1] }
    assert_operator @elapsed - @committed_at, :>=, 83
  end

  def test_eligibility_is_checked_again_at_the_last_build_read
    receipt = approved
    intent = store.coordinate(receipt)
    @on_read = ->(path) { @build["attributes"]["expired"] = true if path == BUILD }
    assert_raises(Failure) { store.release(intent) }
    assert_empty @writes
  end

  def test_missing_or_invalid_build_stops_before_edits
    [nil, "", "0", "-1", "latest", "42\n43"].each do |number|
      assert_raises(StandardError) { store(@source.merge("build_number" => number)).prepare("AFTER_APPROVAL") }
    end
    assert_empty @writes
  end

  def test_frozen_notes_and_gallery_checks
    ["", "Cantinarr 2.0.0\n", "Cantinarr 1.9.0\nOther", "Cantinarr 2.0.0\nOld    copy"].each do |notes|
      File.write(@notes, notes)
      assert_raises(Failure) { store.listing }
    end
    File.write(@notes, "Cantinarr 2.0.0\nNew")
    path = "#{@root}/screenshot_gallery.txt"
    File.write(path, File.read(path).sub(/ [a-f0-9]{64}/, " invalid"))
    assert_raises(Failure) { store.listing }
    File.delete(@notes)
    assert_raises(Errno::ENOENT) { store.listing }
    assert_empty @writes
  end

  def test_independent_readback_rejects_drift_and_bad_declarations
    plan = store.prepare("AFTER_APPROVAL")
    @writes.clear
    shot = @db[direct(2)].first["attributes"]
    [[shot, "fileSize", 42], [shot, "sourceFileChecksum", nil], [shot["imageAsset"], "width", 2],
     [shot, "fileName", "other"], [@db["appInfos/info/ageRatingDeclaration"]["attributes"], "parentalControls", true],
     [@db["#{VERSION}/appStoreReviewDetail"]["attributes"], "notes", "stale"],
     [@version["attributes"], "releaseType", "MANUAL"], [@version["attributes"], "usesIdfa", true]].each do |row, key, value|
      old = row[key]
      row[key] = value
      assert_raises(Failure, key) { store.submit(plan) }
      row[key] = old
    end
    assert_empty @writes
  end

  def test_unexpected_inherited_set_stops_before_create
    @versions.shift
    @db[@sets] << row("appScreenshotSets", "foreign", "screenshotDisplayType" => "APP_IPHONE_65")
    assert_raises(Failure) { store.listing }
    assert_empty @writes
    @db[@sets].pop
    store.listing
    assert_equal ["appStoreVersions"], @writes.map { |r| r[1] }
  end
end
