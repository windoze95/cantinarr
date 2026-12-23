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

  def test_normalizes_play_certificate_encodings_without_changing_pin
    digest = 'fb' * 32
    bytes = [digest].pack('H*')
    [digest.upcase, digest.upcase.scan(/../).join(':'),
     Base64.strict_encode64(bytes), Base64.urlsafe_encode64(bytes, padding: false)].each do |value|
      group = OpenStruct.new(certificate_sha256_hash: value,
                             generated_universal_apk: OpenStruct.new(download_id: 'universal'))
      stub = service(groups: [group])
      assert_equal digest, PlaySignedApk.fetch(stub, 512, 'app.apk', pinned_cert: digest)
      assert_equal ['universal', 'app.apk'], stub.instance_variable_get(:@download)
    end
  end

  def test_rejects_invalid_certificate_values_before_download
    [nil, 'a' * 63, ('a:' * 31) + 'aa', 'a' * 43, Base64.strict_encode64('a' * 31)].each do |value|
      group = OpenStruct.new(certificate_sha256_hash: value,
                             generated_universal_apk: OpenStruct.new(download_id: 'universal'))
      stub = service(groups: [group])
      capture_io { assert_raises(SystemExit) { PlaySignedApk.fetch(stub, 512, 'app.apk') } }
      assert_nil stub.instance_variable_get(:@download)
    end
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
