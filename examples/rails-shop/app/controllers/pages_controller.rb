class PagesController < ApplicationController
  def show
    @done = Ping.where.not(done_at: nil).count
    @total = Ping.count
    @heartbeats = Heartbeat.where(created_at: 1.hour.ago..).count
    @uploads = Upload.with_attached_file.order(:id)
    @cached_at = Rails.cache.fetch("cached_at", expires_in: 30.seconds) { Time.current }
    @tables = ActiveRecord::Base.connection.tables.sort
    @cable_messages = SolidCable::Message.count
  end
end
