require "base64"
require "minitest/autorun"
require "tempfile"
require "tmpdir"
require "fileutils"

# Execute the real lane body with a recording store boundary. A regression to
# selecting the newest build fails even when the requested build is older.
class AppStoreReleaseTest < Minitest::Test
  class Store
    UI = Class.new do
      def self.user_error!(message)
        raise ArgumentError, message
      end
      def self.message(_message); end
    end
    module Spaceship
      module ConnectAPI
        module App
          class << self
            attr_accessor :record
          end
          def self.find(identifier)
            raise "Unexpected app" unless identifier == "codes.julian.cantinarr"
            record
          end
        end
        module Build
          class << self
            attr_accessor :records
          end
          def self.all(app_id:, platform:, version: nil, processing_states: "PROCESSING,FAILED,INVALID,VALID", **_options)
            raise "Unexpected app" unless app_id == "cantinarr-app"
            records.select do |build|
              build.platform == platform && (version.nil? || build.app_version == version) &&
                processing_states.split(",").include?(build.processing_state)
            end
          end
        end
      end
    end
    attr_reader :submissions

    def initialize
      @lanes = {}
      @submissions = []
      instance_eval(File.read(File.expand_path("../../app/ios/fastlane/Fastfile", __dir__)))
    end

    def default_platform(_value); end
    def desc(_value); end
    def platform(_value); yield; end
    def lane(name, &body); @lanes[name] = body; end
    def private_lane(name, &body)
      define_singleton_method(name) { |options = {}| body.call(options) }
    end
    def app_store_connect_api_key(**_options); {}; end
    def latest_testflight_build_number(**_options); raise "Never choose latest for production"; end
    def deliver(**options); @submissions << options; end
    def release; @lanes.fetch(:release).call; end
    def metadata; @lanes.fetch(:metadata).call; end
    def next_build_number; @lanes.fetch(:next_build_number).call; end
  end

  Localization = Struct.new(:locale, :whats_new)
  Version = Struct.new(:version_string, :notes) do
    def get_app_store_version_localizations
      [Localization.new("en-US", notes)]
    end
  end
  App = Struct.new(:live, :editable) do
    def id; "cantinarr-app"; end

    def get_live_app_store_version(platform:)
      raise "Expected iOS" unless platform == "IOS"
      live
    end

    def get_edit_app_store_version(platform:)
      raise "Expected iOS" unless platform == "IOS"
      editable
    end
  end

  NOTES = "Cantinarr 1.0.0\n\nAdds a new request view."

  Build = Struct.new(:version, :app_version, :platform, :processing_state, :expired)

  def setup
    @previous = ENV.to_h
    ENV["APP_STORE_CONNECT_API_KEY_B64"] = Base64.strict_encode64("test-only")
    ENV["APP_VERSION"] = "1.0.0"
    @metadata = Dir.mktmpdir("appstore-release-test")
    ENV["APP_STORE_METADATA_PATH"] = @metadata
    ENV.delete("APP_STORE_PRODUCTION_SUBMISSION")
    FileUtils.mkdir_p(File.join(@metadata, "en-US"))
    @notes_path = File.join(@metadata, "en-US", "release_notes.txt")
    File.write(@notes_path, NOTES + "\n")
    @app = App.new(Version.new("0.9.0", "Cantinarr 0.9.0\n\nImproves sign-in."),
                   Version.new("1.0.0", NOTES))
    Store::Spaceship::ConnectAPI::App.record = @app
    @store = Store.new
    Store::Spaceship::ConnectAPI::Build.records = []
  end

  def teardown
    FileUtils.remove_entry(@metadata) if @metadata
    ENV.replace(@previous)
  end

  def test_submits_exact_build_and_waits_for_manual_production_release
    ENV["APP_BUILD_NUMBER"] = "42"
    @store.release
    request = @store.submissions.fetch(0)
    assert_equal "42", request[:build_number]
    assert_equal "1.0.0", request[:app_version]
    assert_equal true, request[:skip_binary_upload]
    assert_equal false, request[:automatic_release]
    assert_equal true, request[:phased_release]
  end

  def test_stale_frozen_notes_stop_production_before_metadata_upload
    ENV["APP_STORE_PRODUCTION_SUBMISSION"] = "true"
    ENV["APP_VERSION"] = "1.2.0"
    File.write(@notes_path, "Cantinarr 1.1.0\n\nOld copy")
    error = assert_raises(ArgumentError) { @store.metadata }
    assert_match "must start with Cantinarr 1.2.0", error.message
    assert_empty @store.submissions
  end

  def test_merely_renaming_the_heading_does_not_make_notes_fresh
    ENV["APP_BUILD_NUMBER"] = "42"
    File.write(@notes_path, "Cantinarr 1.0.0\n\nImproves   sign-in.")
    error = assert_raises(ArgumentError) { @store.release }
    assert_match "repeat the live version", error.message
    assert_empty @store.submissions
  end

  def test_wrong_or_missing_uploaded_notes_stop_submission
    ENV["APP_BUILD_NUMBER"] = "42"
    [nil, "", "Still the old notes"].each do |notes|
      @app.editable.notes = notes
      error = assert_raises(ArgumentError) { @store.release }
      assert_match "does not match the frozen en-US notes", error.message
    end
    @app.editable.version_string = "1.1.0"
    error = assert_raises(ArgumentError) { @store.release }
    assert_match "does not have the selected editable iOS version", error.message
    assert_empty @store.submissions
  end

  def test_missing_or_heading_only_frozen_notes_stop_submission
    ENV["APP_BUILD_NUMBER"] = "42"
    File.write(@notes_path, "Cantinarr 1.0.0\n")
    assert_raises(ArgumentError) { @store.release }
    File.delete(@notes_path)
    error = assert_raises(ArgumentError) { @store.release }
    assert_match "Missing public iOS release notes", error.message
    assert_empty @store.submissions
  end

  def test_missing_or_invalid_build_cannot_submit
    [nil, "", "0", "-1", "latest", "42\n43"].each do |number|
      ENV["APP_BUILD_NUMBER"] = number
      assert_raises(ArgumentError) { @store.release }
    end
    assert_empty @store.submissions
  end

  def next_number(builds)
    Store::Spaceship::ConnectAPI::Build.records = builds
    Tempfile.create("testflight-build-output") do |file|
      ENV["GITHUB_OUTPUT"] = file.path
      @store.next_build_number
      file.rewind
      file.read
    end
  end

  def test_new_marketing_version_does_not_reuse_expired_equivalent_train
    # APP_VERSION is 1.0.0; Apple's older equivalent train is named 1.0.
    builds = [Build.new("447", "0.1.0", "IOS", "VALID", false),
              Build.new("1", "1.0", "IOS", "VALID", true)]
    assert_equal "build_number=448\n", next_number(builds)
  end

  def test_reserves_highest_number_regardless_of_upload_order_or_processing_state
    %w[PROCESSING FAILED INVALID VALID].each do |state|
      builds = [Build.new("8", "1.0.0", "IOS", "VALID", false),
                Build.new("600", "0.1.0", "IOS", state, true)]
      assert_equal "build_number=601\n", next_number(builds)
    end
  end

  def test_dotted_historical_build_and_other_platform
    builds = [Build.new("447", "0.1.0", "IOS", "VALID", false),
              Build.new("449.2.3", "1.0", "IOS", "VALID", true),
              Build.new("999", "1.0.0", "MAC_OS", "VALID", false)]
    assert_equal "build_number=450\n", next_number(builds)
  end

  def test_empty_build_history_starts_at_one
    assert_equal "build_number=1\n", next_number([])
  end

  def test_unreadable_build_number_cannot_allocate_an_upload
    assert_raises(ArgumentError) do
      next_number([Build.new("not-a-number", "1.0", "IOS", "VALID", false)])
    end
  end
end
