class PingsChannel < ApplicationCable::Channel
  def subscribed
    stream_from "pings"
  end
end
