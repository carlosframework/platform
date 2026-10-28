class CrashWorkerJob < ApplicationJob
  # The job runs in a worker that bin/jobs forked, so its parent is the
  # process the platform started.
  def perform
    Process.kill("KILL", Process.ppid)
  end
end
