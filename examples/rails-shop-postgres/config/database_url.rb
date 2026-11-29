# config/database_url.rb
# This app has no database but the one DATABASE_URL names. Check it before
# Rails reads it, and stop at boot with a clear line, before web, release or
# a console gets further. Neither line quotes the value or the parser's
# error: both can hold the password, and release output reaches the app log.
require "uri"

module DatabaseUrl
  NOT_SET = "DATABASE_URL is not set. this app keeps its data in Postgres and has no other database. set DATABASE_URL to a postgres:// URL."
  NOT_VALID = "DATABASE_URL is not a valid Postgres URL. it needs a postgres:// or postgresql:// scheme, a host and a database name, and any special character in the user or password must be percent-encoded."

  def self.check!(value, required:)
    if value.to_s.strip.empty?
      abort NOT_SET if required
      return
    end
    abort NOT_VALID unless valid?(value)
  end

  # Both URI parsers must accept it: Active Record parses DATABASE_URL with
  # the RFC 2396 one, and the RFC 3986 one is stricter about the host.
  def self.valid?(value)
    [URI::RFC2396_Parser.new, URI::RFC3986_Parser.new].all? do |parser|
      uri = parser.parse(value)
      %w[postgres postgresql].include?(uri.scheme) &&
        !uri.host.to_s.empty? &&
        !uri.path.to_s.delete_prefix("/").empty?
    end
  rescue StandardError
    false
  end
end
