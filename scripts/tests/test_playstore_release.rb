require "digest"
require "fileutils"
require "tmpdir"
require "minitest/autorun"

ENV["FASTLANE_SKIP_UPDATE_CHECK"] = "1"
ENV["FASTLANE_SKIP_ACTION_SUMMARY"] = "1"
ENV["FASTLANE_HIDE_TIMESTAMP"] = "1"
ENV["FASTLANE_OPT_OUT_USAGE"] = "1"

gem "fastlane", "2.241.2"
require "fastlane"
require "fastimage"
require "supply"
require "supply/options"
require "supply/client"
Fastlane.load_actions

# Run the actual Fastfile and Supply uploader against an in-memory Play client.
# No credentials, Android SDK, bundle parsing, or network calls are needed.
class PlayReleaseTest < Minitest::Test
  FASTFILE = File.expand_path("../../app/android/fastlane/Fastfile", __dir__)
  ANDROID = File.expand_path("..", File.dirname(FASTFILE))
  VERSION_CODE = 244

  # The complete #674 Play gallery, in Supply upload order.
  GALLERY = {
    "phoneScreenshots" => <<~SHOTS,
      01_discover.png 1080x2400 ba24bf4d9a5ea56b58f0271f27a5662d40f9882b7f4bb08bf073556efda9c86b
      02_seasons.png 1080x2400 cf540c335183515abb47cf5cd167b610f88c9fc01167d344700adac1dca0588d
      03_search.png 1080x2400 75bed4b5299e5a5e549d61ad9e6be59ca4d057bb7351a515b20de0bcdd943c41
      04_books.png 1080x2400 f3177b03692a8979f62db0a8c155537a0748b8461f1ff8d622dc3ede9e924c76
      05_tv_library.png 1080x2400 3ead814f92f604478787b759ea4af8e7e947d6197f4235adbc92a94fdc96b1b6
      06_releases.png 1080x2400 230c4402b3bec2862b39392731e254fc717669a690fd27ee3df67fac703749fa
      07_downloads.png 1080x2400 dc054f8822f53be2fcaba7ed930dd5d91c90046ad0411e2230fc16bc53a165c0
      08_music.png 1080x2400 4ad3df866ebb5487f39379490dc8ae13bb08d97d1c2cfd4db131c5e9577f4a5c
    SHOTS
    "tenInchScreenshots" => <<~SHOTS,
      01_discover.png 1600x2560 34ac6f978f459e67fa3bb3c73c4a47e115a204102a3b2f07acd47f81033b2b06
      02_seasons.png 1600x2560 3e80dd5f8e9768e0fb66b28372aa084f932447178410b6a422b1eaf1ebf49197
      03_search.png 1600x2560 ec97ba50d41920026187414172a7e9e8e8341aa17573d15ac2596fe715545bd6
      04_books.png 1600x2560 b24256b4bac8a2288842e7aad50c9affb56ef961eba39e8c54f416be098d4fb4
      05_tv_library.png 1600x2560 1c8eafdb88d1584eadb6bda6280cb743fe7877065c7a2a76474b7dd2bedd49ab
      06_releases.png 1600x2560 3a02a87d394ce97fdd1aeb1e4477d11c5727cc952b6ad7b496bb0a02b0dc38e1
      07_downloads.png 1600x2560 beecea2a6a64774129c278e91fea716fffd8c57f8ca8e8a9847f9c4b95b23bc6
      08_music.png 1600x2560 b43fdba977653fd8f518fc8a7cc462073dcc2866e086e3429a1b12c0e7c83302
    SHOTS
  }.freeze

  class PlayClient
    attr_reader :published, :bundle_uploads, :commits, :update_attempts
    attr_reader :image_uploads, :cleared_screenshot_sets
    attr_accessor :fail_track, :extra_alpha_release

    def initialize
      @published = { "alpha" => release(242), "beta" => release(243), "internal" => release(7) }
      @bundle_uploads = 0
      @commits = 0
      @update_attempts = []
      @image_uploads = []
      @cleared_screenshot_sets = []
    end

    def release(code)
      Google::Apis::AndroidpublisherV3::Track.new(releases: [
        Google::Apis::AndroidpublisherV3::TrackRelease.new(version_codes: [code.to_s], status: "completed")
      ])
    end

    def begin_edit(package_name:)
      raise "Unexpected package" unless package_name == "codes.julian.cantinarr"

      @edit = Marshal.load(Marshal.dump(@published))
    end

    def upload_bundle(_path)
      @bundle_uploads += 1
      raise "Duplicate bundle upload" if @bundle_uploads > 1

      VERSION_CODE
    end

    def tracks(name)
      @edit[name] ? [Marshal.load(Marshal.dump(@edit[name]))] : []
    end

    def track_version_codes(name)
      tracks(name).flat_map(&:releases).flat_map(&:version_codes).map(&:to_i)
    end

    def get_edit_track(name)
      tracks(name).first
    end

    def abort_current_edit
      @edit = nil
    end

    def update_track(name, track)
      @update_attempts << name
      raise "Play rejected #{name}" if name == fail_track

      # The Play API returns version codes as strings.
      track.releases.each { |release| release.version_codes.map!(&:to_s) }
      @edit[name] = track
    end

    def upload_changelogs(track, name)
      update_track(name, track)
    end

    def listing_for_language(language)
      listing = Google::Apis::AndroidpublisherV3::Listing.new(language: language)
      def listing.save; end
      listing
    end

    def clear_screenshots(image_type:, language:)
      @cleared_screenshot_sets << [language, image_type]
    end

    def upload_image(image_path:, image_type:, language:)
      @image_uploads << [language, image_type, image_path]
    end

    def commit_current_edit!
      @published = @edit
      @commits += 1
      if extra_alpha_release && @commits == 1
        @published["alpha"].releases.concat(release(999).releases)
      end
    end
  end

  def setup
    @previous_env = ENV.to_h
    @play = PlayClient.new
    play = @play
    Supply::Client.define_singleton_method(:make_from_config) { |**_options| play }
    @tmp = Dir.mktmpdir("cantinarr-play-release-")
    @android = File.join(@tmp, "android")
    notes = File.join(@android, "fastlane/metadata/android/en-US/changelogs")
    FileUtils.mkdir_p(notes)
    File.write(File.join(notes, "default.txt"), "Release notes for this build")
    bundle = File.join(@tmp, "build/app/outputs/bundle/release/app-release.aab")
    FileUtils.mkdir_p(File.dirname(bundle))
    File.write(bundle, "Bundle bytes are handled by the fake Play client")
    %w[PLAY_TRACK PLAY_VERSION_CODE PLAY_RELEASE_STATUS PLAY_JSON_KEY_PATH PLAY_OWNER_CANDIDATE].each { |key| ENV.delete(key) }
  end

  def teardown
    ENV.replace(@previous_env) if @previous_env
    FileUtils.remove_entry(@tmp) if @tmp
  end

  def publish(track: nil, status: "completed", version_code: VERSION_CODE.to_s)
    ENV["PLAY_TRACK"] = track
    ENV["PLAY_RELEASE_STATUS"] = status
    ENV["PLAY_VERSION_CODE"] = version_code
    Dir.chdir(@android) do
      # Reuse the parsed lane definitions; every action still executes normally.
      capture_subprocess_io do
        @@fastfile ||= Fastlane::FastFile.new.parse(File.read(FASTFILE))
        @@fastfile.runner.execute(:beta, :android)
      end
    end
  end

  def assert_release(track, code: VERSION_CODE, status: "completed")
    release = @play.published.fetch(track).releases.first
    assert_equal [code.to_s], release.version_codes
    assert_equal status, release.status
    release
  end

  def test_listing_uploads_only_the_approved_screenshot_sets_in_order
    ENV.delete("SUPPLY_METADATA_PATH")
    ENV.delete("SUPPLY_SYNC_IMAGE_UPLOAD")
    Dir.chdir(ANDROID) do
      capture_subprocess_io do
        @@fastfile ||= Fastlane::FastFile.new.parse(File.read(FASTFILE))
        @@fastfile.runner.execute(:listing, :android)
      end
    end

    expected_sets = GALLERY.keys.map { |type| ["en-US", type] }
    assert_equal expected_sets.sort, @play.cleared_screenshot_sets.sort
    uploads = @play.image_uploads.reject { |_, type, _| %w[icon featureGraphic].include?(type) }
    by_set = uploads.group_by { |language, type, _| [language, type] }
    assert_equal expected_sets.sort, by_set.keys.sort
    metadata = File.join(ANDROID, "fastlane/metadata/android")
    graphics = %w[icon.png featureGraphic.png].map { |name| File.join(metadata, "en-US/images", name) }
    screenshot_paths = Dir.glob(File.join(metadata, "*/images/**/*"), File::FNM_DOTMATCH)
                          .select { |path| File.file?(path) } - graphics
    assert_equal screenshot_paths.sort, uploads.map(&:last).sort
    by_set.each do |(_, type), images|
      actual = images.map do |_, _, path|
        [File.basename(path), FastImage.size(path).join("x"), Digest::SHA256.file(path).hexdigest]
      end
      assert_equal GALLERY.fetch(type).lines.map(&:split), actual, type
    end
  end

  def test_default_publishes_one_bundle_and_its_notes_to_both_tracks
    publish
    alpha = assert_release("alpha")
    beta = assert_release("beta")
    assert_equal "Release notes for this build", alpha.release_notes.first.text
    assert_equal alpha.release_notes.map(&:to_h), beta.release_notes.map(&:to_h)
    assert_release("internal", code: 7)
    assert_equal 1, @play.bundle_uploads
    assert_equal 2, @play.commits
  end

  def test_explicit_both_keeps_draft_status_on_both_tracks
    publish(track: "both", status: "draft")
    assert_release("alpha", status: "draft")
    assert_release("beta", status: "draft")
    assert_equal 1, @play.bundle_uploads
  end

  def test_candidate_reaches_owner_and_both_public_tracks_from_one_upload
    ENV["PLAY_OWNER_CANDIDATE"] = "true"
    publish
    %w[alpha beta internal].each do |track|
      release = assert_release(track)
      assert_equal "Release notes for this build", release.release_notes.first.text
    end
    assert_equal 1, @play.bundle_uploads
    assert_equal 3, @play.commits
  end

  def test_candidate_cannot_skip_public_testing
    ENV["PLAY_OWNER_CANDIDATE"] = "true"
    assert_raises(FastlaneCore::Interface::FastlaneError) { publish(track: "internal") }
    assert_equal 0, @play.bundle_uploads
  end

  %w[alpha beta internal].each do |track|
    define_method("test_explicit_#{track}_leaves_other_tracks_untouched") do
      others = @play.published.reject { |name, _| name == track }
      before = Marshal.dump(others)
      publish(track: track, version_code: nil)
      assert_release(track)
      assert_equal before, Marshal.dump(@play.published.reject { |name, _| name == track })
      assert_equal 1, @play.bundle_uploads
      assert_equal 1, @play.commits
    end
  end

  def test_promotion_selects_this_build_when_alpha_has_multiple_releases
    @play.extra_alpha_release = true
    publish
    assert_release("beta")
    assert_equal 1, @play.bundle_uploads
  end

  def test_rejects_invalid_targets_before_uploading
    ["", "production", "typo"].each do |track|
      error = assert_raises(FastlaneCore::Interface::FastlaneError) { publish(track: track) }
      assert_match(/PLAY_TRACK must be/, error.message)
    end
    assert_equal 0, @play.bundle_uploads
    assert_equal 0, @play.commits
  end

  def test_requires_an_exact_positive_build_number_before_uploading_to_both
    [nil, "", "0", "-1", "244oops"].each do |code|
      error = assert_raises(FastlaneCore::Interface::FastlaneError) { publish(version_code: code) }
      assert_match(/PLAY_VERSION_CODE must be/, error.message)
    end
    assert_equal 0, @play.bundle_uploads
    assert_equal 0, @play.commits
  end

  def test_a_mismatched_build_number_fails_instead_of_promoting_another_release
    error = assert_raises(FastlaneCore::Interface::FastlaneError) { publish(version_code: "999") }
    assert_match(/doesn't have any releases/, error.message)
    assert_release("beta", code: 243)
    assert_equal 1, @play.commits
  end

  def test_a_failed_closed_upload_does_not_attempt_open_testing
    @play.fail_track = "alpha"
    error = assert_raises(RuntimeError) { publish }
    assert_equal "Play rejected alpha", error.message
    assert_equal ["alpha"], @play.update_attempts
    assert_release("alpha", code: 242)
    assert_release("beta", code: 243)
    assert_equal 0, @play.commits
  end

  def test_a_failed_open_promotion_fails_the_lane_after_closed_testing_was_updated
    @play.fail_track = "beta"
    error = assert_raises(RuntimeError) { publish }
    assert_equal "Play rejected beta", error.message
    assert_release("alpha")
    assert_release("beta", code: 243)
    assert_equal 1, @play.bundle_uploads
    assert_equal 1, @play.commits
  end

  def promote_to_production(code = VERSION_CODE.to_s)
    ENV["PLAY_VERSION_CODE"] = code
    Dir.chdir(@android) do
      capture_subprocess_io do
        @@fastfile ||= Fastlane::FastFile.new.parse(File.read(FASTFILE))
        @@fastfile.runner.execute(:release, :android)
      end
    end
  end

  def test_production_uses_selected_candidate_without_another_bundle_upload
    @play.published["alpha"] = @play.release(VERSION_CODE)
    promote_to_production
    assert_release("production")
    assert_equal 0, @play.bundle_uploads
  end

  def test_production_retry_is_a_no_op
    @play.published["production"] = @play.release(VERSION_CODE)
    promote_to_production
    assert_empty @play.update_attempts
    assert_equal 0, @play.bundle_uploads
  end

  %w[draft halted inProgress].each do |status|
    define_method("test_production_publish_completes_an_existing_#{status}_release") do
      @play.published["alpha"] = @play.release(VERSION_CODE)
      @play.published["production"] = @play.release(VERSION_CODE)
      @play.published["production"].releases.first.status = status
      promote_to_production
      assert_release("production", status: "completed")
      assert_equal ["production"], @play.update_attempts
      assert_equal 0, @play.bundle_uploads
    end
  end

  def test_old_release_cannot_replace_newer_production
    @play.published["production"] = @play.release(VERSION_CODE + 1)
    assert_raises(FastlaneCore::Interface::FastlaneError) { promote_to_production }
    assert_empty @play.update_attempts
  end

  def test_missing_candidate_is_not_replaced_with_latest
    assert_raises(FastlaneCore::Interface::FastlaneError) { promote_to_production("999") }
    assert_empty @play.update_attempts
    assert_equal 0, @play.bundle_uploads
  end

  def test_production_requires_exact_version_code
    [nil, "", "latest", "0", "42\n43"].each do |value|
      assert_raises(FastlaneCore::Interface::FastlaneError) { promote_to_production(value) }
    end
    assert_empty @play.update_attempts
  end
end
