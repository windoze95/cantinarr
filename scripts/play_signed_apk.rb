# frozen_string_literal: true

require 'base64'

# Download the distribution-signed universal APK for a completed Play release.
module PlaySignedApk
  PACKAGE = 'codes.julian.cantinarr'
  SCOPE = 'https://www.googleapis.com/auth/androidpublisher'

  def self.certificate_digest(value)
    return unless value.is_a?(String)

    case value
    when /\A[0-9a-fA-F]{64}\z/
      value.downcase
    when /\A(?:[0-9a-fA-F]{2}:){31}[0-9a-fA-F]{2}\z/
      value.delete(':').downcase
    when /\A(?:[A-Za-z0-9+\/]{43}|[A-Za-z0-9_-]{43})=?\z/
      normalized = value.delete_suffix('=').tr('-_', '+/')
      bytes = Base64.strict_decode64(normalized + '=')
      bytes.unpack1('H*') if bytes.bytesize == 32 && Base64.strict_encode64(bytes) == normalized + '='
    end
  rescue ArgumentError
    nil
  end

  def self.fetch(service, code, output, pinned_cert: nil)
    # The promotion job requests a completed rollout. The read-only endpoint
    # also confirms that Play review and publishing finished for this exact code.
    releases = service.list_application_track_releases("applications/#{PACKAGE}/tracks/production").releases
    published = Array(releases).any? do |release|
      release.release_lifecycle_state == 'RELEASE_LIFECYCLE_STATE_PUBLISHED' &&
        Array(release.active_artifacts).any? { |artifact| artifact.version_code.to_i == code }
    end
    return nil unless published
    groups = Array(service.list_generatedapks(PACKAGE, code).generated_apks)
    groups = groups.select { |g| g.generated_universal_apk && (!pinned_cert || certificate_digest(g.certificate_sha256_hash) == pinned_cert) }
    abort 'Expected one Play-signed universal APK; check the app signing certificate selection' unless groups.one?
    group = groups.first
    cert = certificate_digest(group.certificate_sha256_hash)
    abort 'Invalid signing certificate fingerprint from Play' unless cert
    service.download_generatedapk(PACKAGE, code, group.generated_universal_apk.download_id, download_dest: output)
    cert
  end
end

if $PROGRAM_NAME == __FILE__
  require 'google/apis/androidpublisher_v3'
  require 'googleauth'
  code = Integer(ARGV.fetch(0), 10)
  abort 'Expected a positive Play version code' unless code.positive?
  pin = ENV.fetch('PLAY_APP_SIGNING_CERT_SHA256', '').delete(':').downcase
  abort 'Invalid configured app signing certificate fingerprint' unless pin.empty? || pin.match?(/\A[0-9a-f]{64}\z/)
  service = Google::Apis::AndroidpublisherV3::AndroidPublisherService.new
  service.authorization = File.open(ENV.fetch('PLAY_JSON_KEY_PATH')) do |key|
    Google::Auth::ServiceAccountCredentials.make_creds(json_key_io: key, scope: PlaySignedApk::SCOPE)
  end
  # Avoid printing HTTP errors that can include credential or download metadata.
  begin
    cert = PlaySignedApk.fetch(service, code, ARGV.fetch(1), pinned_cert: pin.empty? ? nil : pin)
    exit 3 unless cert
    puts cert
  rescue Google::Apis::Error, Signet::AuthorizationError => error
    abort "Play APK lookup or download failed (#{error.class})"
  end
end
