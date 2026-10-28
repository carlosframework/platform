class UploadsController < ApplicationController
  def create
    Upload.create!(file: params.require(:file))
    redirect_to root_path
  end

  def show
    redirect_to rails_blob_path(Upload.find(params[:id]).file)
  end
end
