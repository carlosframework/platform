require_relative "boot"

require "rails"
require_relative "database_url"
DatabaseUrl.check!(ENV["DATABASE_URL"], required: Rails.env.production?)

require "active_model/railtie"
require "active_record/railtie"
require "action_controller/railtie"

Bundler.require(*Rails.groups)

module Shop
  class Application < Rails::Application
    config.load_defaults 8.1

    # JSON and plain text only: no views, cookies or sessions.
    config.api_only = true
  end
end
