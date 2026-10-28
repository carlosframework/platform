class CrashesController < ApplicationController
  # This endpoint authenticates by its X-Crash-Token header, not a session.
  skip_forgery_protection

  def create
    return head :not_found unless crash_token_matches?

    case params[:what]
    when "web"
      Process.kill("KILL", Process.pid)
    when "worker"
      CrashWorkerJob.perform_later
      head :accepted
    else
      head :not_found
    end
  end

  private

  def crash_token_matches?
    ENV["SHOP_CRASH_TOKEN"].present? &&
      ActiveSupport::SecurityUtils.secure_compare(request.headers["X-Crash-Token"].to_s, ENV["SHOP_CRASH_TOKEN"])
  end
end
