# config/puma.rb
threads_count = ENV.fetch("RAILS_MAX_THREADS", 3)
threads threads_count, threads_count

if ENV["CARLOS_SOCKET"]
  bind "unix://#{ENV["CARLOS_SOCKET"]}"
else
  port ENV.fetch("PORT", 3000)
end

plugin :tmp_restart
