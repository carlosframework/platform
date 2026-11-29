Rails.application.routes.draw do
  # `GET /` does not touch the database, so web passes its health check
  # whether or not anyone has visited yet.
  root "visits#up"

  # `GET /visits` reads Postgres; `POST /visits` writes a row and reads it back.
  resource :visits, only: [:show, :create]
end
