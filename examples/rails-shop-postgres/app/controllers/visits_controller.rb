class VisitsController < ApplicationController
  def up
    render plain: "shop is running\n"
  end

  def show
    render json: report
  end

  def create
    Visit.create!
    render json: report, status: :created
  end

  private

  # What this test checks: the row count, and which Postgres server answered.
  def report
    row = Visit.connection.select_one(<<~SQL)
      SELECT current_database() AS database,
             host(inet_server_addr()) AS server,
             current_setting('server_version') AS version
    SQL
    {
      visits: Visit.count,
      adapter: Visit.connection.adapter_name,
      database: row["database"],
      server: row["server"],
      version: row["version"]
    }
  end
end
