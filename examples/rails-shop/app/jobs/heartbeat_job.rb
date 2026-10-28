class HeartbeatJob < ApplicationJob
  def perform
    Heartbeat.create!
  end
end
