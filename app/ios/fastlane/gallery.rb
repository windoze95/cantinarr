require "digest"
require "uri"

class StoreRelease
  class InconsistentGallery < StandardError; end
  COUNTS = { "APP_IPHONE_67" => 10, "APP_IPAD_PRO_3GEN_129" => 10, "APP_IPHONE_DUO" => 2 }.freeze

  def originals
    @originals ||= begin
      manifest = File.readlines("#{@root}/screenshot_gallery.txt").map(&:split).group_by(&:shift)
      check(manifest.transform_values(&:size) == COUNTS)
      paths = Dir.glob("#{@root}/screenshots/**/*").select { |p| File.file?(p) }
      expected = manifest.values.flatten(1).map { |name,| "#{@root}/screenshots/en-US/#{name}" }
      check(paths.sort == expected.sort)
      manifest.transform_values do |rows|
        rows.map do |name, dims, sha|
          check(name.match?(/\A[\w-]+\.png\z/))
          path = "#{@root}/screenshots/en-US/#{name}"
          bytes = File.binread(path)
          width, height = bytes.byteslice(16, 8).unpack("NN")
          check(bytes.start_with?("\x89PNG\r\n\x1a\n".b) && "#{width}x#{height}" == dims &&
                Digest::SHA256.hexdigest(bytes) == sha)
          { "fileName" => name, "fileSize" => bytes.size, "sourceFileChecksum" => Digest::MD5.hexdigest(bytes),
            "width" => width, "height" => height }
        end
      end
    end
  end

  def inventory(version)
    sets = {}
    seen = {}
    locs = locales("appStoreVersions/#{version}", "appStoreVersionLocalizations")
    if version == @vid
      @gallery_locale ||= locs.fetch("en-US")
      check(@gallery_locale == locs.fetch("en-US"))
    end
    locs.each do |language, loc|
      all("appStoreVersionLocalizations/#{loc}/appScreenshotSets").each do |set|
        display = attrs(set).fetch("screenshotDisplayType")
        sid = id(set, "appScreenshotSets")
        check(language == "en-US" && COUNTS.key?(display) && !sets.key?(display) && !seen[sid])
        seen[sid] = true
        links = all("appScreenshotSets/#{sid}/relationships/appScreenshots").map { |r| id(r, "appScreenshots") }
        direct = all("appScreenshotSets/#{sid}/appScreenshots").to_h { |r| [id(r, "appScreenshots"), attrs(r)] }
        raise InconsistentGallery unless links.sort == direct.keys.sort
        shots = links.map do |aid|
          check(!seen[aid])
          seen[aid] = true
          a = direct.fetch(aid)
          [aid, a.slice("fileName", "fileSize").merge(
            "width" => a.dig("imageAsset", "width"), "height" => a.dig("imageAsset", "height"),
            "sourceFileChecksum" => a["sourceFileChecksum"]&.downcase), a.dig("assetDeliveryState", "state")]
        end
        names = shots.map { |_, a,| a.fetch("fileName") }
        check(names.uniq == names && (names - originals[display].map { |a| a["fileName"] }).empty?)
        sets[display] = [sid, shots]
      end
    end
    check(sets.keys.sort == COUNTS.keys.sort)
    if version == @vid
      membership = sets.transform_values(&:first)
      @gallery_sets ||= membership
      check(@gallery_sets == membership)
    end
    sets
  end

  # Child endpoints can still serve a detached set. Re-read the complete
  # parent mapping after the child reads, including for each upload part.
  def gallery_write!(&inventory_check)
    editable!(&inventory_check)
    rows = all("appStoreVersionLocalizations/#{@gallery_locale}/appScreenshotSets")
    current = rows.to_h { |set| [attrs(set).fetch("screenshotDisplayType"), id(set, "appScreenshotSets")] }
    check(rows.size == current.size && current == @gallery_sets)
    check(locales("appStoreVersions/#{@vid}", "appStoreVersionLocalizations").fetch("en-US") == @gallery_locale)
    full_rollout!
  end

  def drift(sets)
    sets.each do |display, (sid, shots)|
      wanted = originals.fetch(display)
      ordered = []
      wanted.each do |asset|
        aid, actual, state = shots.find { |_, a,| a["fileName"] == asset["fileName"] }
        return [:upload, sid, asset] unless aid
        return [:wait] unless state == "FAILED" || (state == "COMPLETE" && actual.values.none?(&:nil?))
        return [:delete, aid] unless state == "COMPLETE" && actual == asset
        ordered << aid
      end
      return [:order, sid, ordered] unless shots.map(&:first) == ordered
    end
    nil
  end

  # Processing and even COMPLETE linkage order have lagged by 83s. Don't
  # mutate on a single view, a changing view or an ambiguous previous write.
  def gallery(version, repair: false)
    attempted = []
    loop do
      first = change = nil
      5.times do |index|
        @pause.call(25) unless index.zero?
        begin
          latest = inventory(version)
        rescue InconsistentGallery
          change = nil
          next
        end
        return latest unless drift(latest)
        first, change = latest, drift(latest) if index.zero?
        change = nil unless first == latest
      end
      check(repair && change && change.first != :wait && !attempted.include?(change))
      attempted << change
      guard = -> { gallery_write! { check(inventory(version) == first) } }
      kind, target, value = change
      case kind
      when :order
        mutate(:patch, "appScreenshotSets/#{target}/relationships/appScreenshots",
               value.map { |aid| ref("appScreenshots", aid) }, &guard)
      when :delete
        mutate(:delete, "appScreenshots/#{target}", nil, &guard)
      when :upload
        upload(target, value, &guard)
      end
    end
  end

  def upload(sid, asset, &guard)
    bytes = File.binread("#{@root}/screenshots/en-US/#{asset.fetch('fileName')}")
    check(Digest::MD5.hexdigest(bytes) == asset["sourceFileChecksum"])
    shot = create("appScreenshots", asset.slice("fileName", "fileSize"), { "appScreenshotSet" => ref("appScreenshotSets", sid) }, &guard)
    aid = id(shot, "appScreenshots")
    check(attrs(shot).slice("fileName", "fileSize") == asset.slice("fileName", "fileSize"))
    offset = 0
    attrs(shot).fetch("uploadOperations").each do |op|
      check(op["method"] == "PUT" && URI(op["url"]).scheme == "https" && op["offset"] == offset &&
            op["length"].positive? && offset + op["length"] <= bytes.size)
      headers = op.fetch("requestHeaders").to_h { |h| [h.fetch("name"), h.fetch("value")] }
      gallery_write!
      response = Spaceship::ConnectAPI::FileUploader.client.put(op["url"], bytes.byteslice(offset, op["length"]), headers)
      check(response.status.between?(200, 299))
      offset += op["length"]
    end
    check(offset == bytes.size)
    patch("appScreenshots", aid, { "uploaded" => true, "sourceFileChecksum" => asset["sourceFileChecksum"] }) { gallery_write! }
  end
end
