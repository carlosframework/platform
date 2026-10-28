class PingsController < ApplicationController
  def create
    PingJob.perform_later(Ping.create!.id)
    redirect_to root_path
  end
end
