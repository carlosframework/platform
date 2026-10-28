class PingJob < ApplicationJob
  def perform(id)
    Ping.find(id).update!(done_at: Time.current)
    ActionCable.server.broadcast("pings", { id: id })
  end
end
