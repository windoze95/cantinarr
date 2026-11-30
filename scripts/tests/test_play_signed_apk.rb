# frozen_string_literal: true
require 'minitest/autorun'
require 'ostruct'
require_relative '../play_signed_apk'

class PlaySignedApkTest < Minitest::Test
  CERT = 'a' * 64
  def service(status: 'RELEASE_LIFECYCLE_STATE_PUBLISHED', code: '512', groups: nil)
    stub = Object.new
    stub.define_singleton_method(:list_application_track_releases) do |parent|
      raise unless parent == 'applications/codes.julian.cantinarr/tracks/production'
      OpenStruct.new(releases: [OpenStruct.new(
        release_lifecycle_state: status, active_artifacts: [OpenStruct.new(version_code: code)]
      )])
    end
    stub.define_singleton_method(:list_generatedapks) do |_, version|
      raise unless version == 512
      OpenStruct.new(generated_apks: groups || [
        OpenStruct.new(certificate_sha256_hash: CERT, generated_universal_apk: OpenStruct.new(download_id: 'universal'))
      ])
    end
    stub.define_singleton_method(:download_generatedapk) do |_, _, id, download_dest:|
      @download = [id, download_dest]
    end
    stub
  end

  def test_completed_production_downloads_exact_universal_apk
    stub = service
    assert_equal CERT, PlaySignedApk.fetch(stub, 512, 'app.apk')
    assert_equal ['universal', 'app.apk'], stub.instance_variable_get(:@download)
  end

  def test_never_downloads_staged_or_different_version
    [service(status: 'RELEASE_LIFECYCLE_STATE_IN_REVIEW'), service(code: '511')].each do |stub|
      assert_nil PlaySignedApk.fetch(stub, 512, 'app.apk')
      assert_nil stub.instance_variable_get(:@download)
    end
  end

  def test_fails_closed_on_missing_or_wrong_signer
    capture_io do
      assert_raises(SystemExit) { PlaySignedApk.fetch(service(groups: []), 512, 'app.apk') }
      assert_raises(SystemExit) { PlaySignedApk.fetch(service, 512, 'app.apk', pinned_cert: 'b' * 64) }
    end
  end
end
