require "base64"
require "digest"
require "minitest/autorun"
require "tempfile"
require "tmpdir"
require "fileutils"
require "yaml"

ENV["FASTLANE_SKIP_UPDATE_CHECK"] = "1"
ENV["FASTLANE_OPT_OUT_USAGE"] = "1"
gem "fastlane", "2.241.2"
require "fastlane"
require "deliver"

# Execute the real lane body with a recording store boundary. A regression to
# selecting the newest build fails even when the requested build is older.
class AppStoreReleaseTest < Minitest::Test
  IOS = File.expand_path("../../app/ios", __dir__)
  SCREENSHOTS = File.join(IOS, "fastlane/screenshots")

  # #800 shipped iPhone and iPad order and artwork, plus the approved Duo pair.
  GALLERY = {
    "APP_IPHONE_67" => <<~SHOTS,
      iphone69_01_discover.png 1320x2868 0c9d971cc2a5cf1993f354db8679e076f99dca142d5a935fbb82ee8594ff1ecc
      iphone69_02_books.png 1320x2868 fd3ff713f4845d8ff590e06b06e24a0dfdcb832a7d71fc2447026292ff10dde8
      iphone69_03_music.png 1320x2868 221a9aeb1a1bbbdf5a9295c8bde48cbe28faaf471750917c3b6f5bc5c1cc0fc2
      iphone69_04_approvals.png 1320x2868 5fd76dcdb01b4d5195895d2fba47b969b273d630a03f8a022a0a52dd7ee621ae
      iphone69_05_downloads.png 1320x2868 3899aec21978d3ab226736ac0d2a4aa61b676f23af2bb3a6ee1337f709c2f769
      iphone69_06_seasons.png 1320x2868 77c156567658912c5b4bbd8f49d599a8f6f18c823848b59a81922052a9b87721
      iphone69_07_search.png 1320x2868 ae30d0bef7b379ecfc3706c0db3e2ef205330eb62ba62a11a1be5e6f16acba50
      iphone69_08_movie_detail.png 1320x2868 9ab7ff1706def5f4c79bae12c841efab5248300c4ccad1f7b822d36b69947203
      iphone69_09_releases.png 1320x2868 8b831383a95c62e3bc7f791b21ed8dfa4d10afc89541c4641f2cae9f32f01856
      iphone69_10_tv_library.png 1320x2868 790a6c0793b6e9838b0c4ac7b6e1df0aa4a0e4e717fb0e172729663023690abd
    SHOTS
    "APP_IPAD_PRO_3GEN_129" => <<~SHOTS,
      ipad13_01_discover.png 2752x2064 9eb0db6865e1cc09ff8931d4dfc574db6ae78b5efe8318baa84116de2a610f24
      ipad13_02_books.png 2752x2064 21bf1d7c280076f6c54e55c6d83f6275adc30b7900a235221df49d4dcbd42468
      ipad13_03_music.png 2752x2064 c32ae3161b7ec705af8b97d68f751c3ce61053b9d61d59d6d7e46fb189c1955b
      ipad13_04_approvals.png 2752x2064 eb064fdc014de865e6cea09c2b337e75dab5430ed908895a9cc661773116ce44
      ipad13_05_downloads.png 2752x2064 abb7eae9d2089591f55824a81bff4737a07c448805691b5ba78f99248df79cef
      ipad13_06_seasons.png 2064x2752 a259c45dfb9754769f241a8023803ea49d0644397b9f326f25824bf9251a664e
      ipad13_07_search.png 2064x2752 efbbd97899e4450441b4ae98bf2a8bc70f94e0bdd0835dd61eb3c60350be1da1
      ipad13_08_movie_detail.png 2064x2752 582c7b26736d5bf27a752812f0f1250ad545dd2af7166a650abfda35138ac1ed
      ipad13_09_releases.png 2064x2752 4d12e01fd4b4242c7781b7da6bb514317191d6ea7f9a642fb6cafbc8e34e9d80
      ipad13_10_tv_library.png 2064x2752 368042b5f3775cceaa7875a69387bdeadc9896930c46312ac1cc5839c74629dc
    SHOTS
    "APP_IPHONE_DUO" => <<~SHOTS,
      iphoneduo_01_outer_portrait.png 1398x2034 75c1cfc32be4da5e9a2a150dc58e3a7f3f01e1d8d38afa403c857c63309a3033
      iphoneduo_02_inner_landscape.png 2853x2007 5016c7dcc6038bb21866060faf272a9f5c8bd49623bdbc41d983e2f48031a1dd
    SHOTS
  }.freeze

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
      instance_eval(File.read(File.join(IOS, "fastlane/Fastfile")))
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

  # Stand-ins for the ASC API. Deliver creates the sets, uploads into them,
  # and orders their contents even when ASC returns them out of order.
  class ScreenshotSet
    Screenshot = Struct.new(:id, :file_name, :path, :source_file_checksum, :asset_delivery_state)

    attr_reader :screenshot_display_type

    def initialize(display_type)
      @screenshot_display_type = display_type
      @uploads = []
    end

    def upload_screenshot(path:, wait_for_processing:)
      name = File.basename(path)
      @uploads << Screenshot.new(name, name, path, Digest::MD5.file(path).hexdigest, { "state" => "COMPLETE" })
    end

    def app_screenshots
      @ordered || @uploads.sort_by(&:file_name).reverse
    end

    def reorder_screenshots(app_screenshot_ids:)
      @ordered = app_screenshot_ids.map { |id| @uploads.find { |shot| shot.id == id } }
    end
  end

  ScreenshotLocalization = Struct.new(:locale, :get_app_screenshot_sets) do
    def create_app_screenshot_set(attributes:)
      set = ScreenshotSet.new(attributes.fetch(:screenshotDisplayType))
      get_app_screenshot_sets << set
      set
    end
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
    ENV.delete("APP_STORE_SCREENSHOTS_PATH")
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
    assert_equal true, request[:skip_screenshots]
    assert_equal false, request[:automatic_release]
    assert_equal true, request[:phased_release]
  end

  def assert_delivered_gallery(options)
    previous_cache = Deliver.cache
    assert_equal true, options[:overwrite_screenshots]
    uploader = Deliver::UploadScreenshots.new
    screenshots = uploader.collect_screenshots(options)
    localization = ScreenshotLocalization.new("en-US", [])
    version = Struct.new(:version_string, :get_app_store_version_localizations).new("1.0.0", [localization])
    app = Object.new
    app.define_singleton_method(:get_edit_app_store_version) { |platform:| version }
    Deliver.cache = { app: app }
    capture_subprocess_io do
      uploader.upload(options.merge(platform: "ios", screenshot_processing_timeout: 1), screenshots)
    end

    sets = localization.get_app_screenshot_sets
    assert_equal GALLERY.keys.sort, sets.map(&:screenshot_display_type).sort
    uploaded_paths = sets.flat_map(&:app_screenshots).map(&:path)
    image_paths = Dir.glob(File.join(options.fetch(:screenshots_path), "**", "*"), File::FNM_DOTMATCH)
                     .select { |path| File.file?(path) && File.extname(path).match?(/\A\.(png|jpe?g)\z/i) }
    assert_equal image_paths.sort, uploaded_paths.sort
    sets.each do |set|
      actual = set.app_screenshots.map do |shot|
        [shot.file_name, FastImage.size(shot.path).join("x"), Digest::SHA256.file(shot.path).hexdigest]
      end
      assert_equal GALLERY.fetch(set.screenshot_display_type).lines.map(&:split), actual, set.screenshot_display_type
    end
  ensure
    Deliver.cache = previous_cache
  end

  def test_default_metadata_delivers_the_full_approved_gallery_in_order
    Dir.chdir(IOS) do
      @store.metadata
      options = @store.submissions.fetch(0)
      assert_equal SCREENSHOTS, File.expand_path(options.fetch(:screenshots_path))
      assert_delivered_gallery(options)
    end
  end

  def test_production_metadata_delivers_the_same_gallery_from_the_selected_checkout
    workflow = YAML.safe_load_file(File.expand_path("../../.github/workflows/appstore-release.yml", __dir__))
    steps = workflow.fetch("jobs").fetch("release").fetch("steps")
    checkout = steps.find { |step| step.dig("with", "path") == ".release-source" }
    assert_equal '${{ steps.build.outputs.sha }}', checkout.dig("with", "ref")
    submit = steps.find { |step| step.dig("env", "APP_STORE_PRODUCTION_SUBMISSION") == "true" }
    assert_equal ["fastlane metadata", "fastlane release"], submit.fetch("run").lines.map(&:strip).grep(/\Afastlane /)
    override = submit.fetch("env").fetch("APP_STORE_SCREENSHOTS_PATH")
    assert_equal '${{ github.workspace }}/.release-source/app/ios/fastlane/screenshots', override

    Dir.mktmpdir("selected-ios-candidate") do |workspace|
      frozen_screenshots = override.sub('${{ github.workspace }}', workspace)
      FileUtils.mkdir_p(File.dirname(frozen_screenshots))
      FileUtils.cp_r(SCREENSHOTS, frozen_screenshots)
      ENV["APP_STORE_SCREENSHOTS_PATH"] = frozen_screenshots
      ENV["APP_STORE_PRODUCTION_SUBMISSION"] = "true"
      Dir.chdir(IOS) do
        @store.metadata
        options = @store.submissions.fetch(0)
        assert_equal frozen_screenshots, options.fetch(:screenshots_path)
        assert_delivered_gallery(options)
      end
    end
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
