class CreatePings < ActiveRecord::Migration[8.1]
  def change
    create_table :pings do |t|
      t.datetime :done_at

      t.timestamps
    end
  end
end
