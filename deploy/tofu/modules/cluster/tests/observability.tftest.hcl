# Бакеты стека наблюдаемости (R2.6.1) без облака: поставщики — заглушки.
# Запуск: make lint-tofu (tofu test в каталоге модуля).

mock_provider "selectel" {}

mock_provider "aws" {
  alias = "objects"
}

mock_provider "aws" {
  alias = "backup"
}

variables {
  name         = "alveola-prod"
  project_id   = "a07abc12310546f1b9291ab3013a7d75"
  region       = "ru-6"
  cluster_type = "HIGH_AVAILABILITY_MULTI_AZ"
  zones        = ["ru-6a", "ru-6b", "ru-6c"]
  node = {
    cpus      = 8
    ram_mb    = 32768
    volume_gb = 100
  }
  nodes_per_zone = 3
  backup_region  = "ru-1"
  buckets = {
    backups  = "alveola-backups-prod"
    firmware = "alveola-firmware"
    exports  = "alveola-exports"
  }
}

# Без observability_buckets бакеты стека не создаются.
run "no_observability_buckets" {
  command = plan

  assert {
    condition     = length(aws_s3_bucket.logs) == 0 && length(aws_s3_bucket.traces) == 0
    error_message = "без observability_buckets бакетов журналов и трасс нет"
  }
  assert {
    condition     = output.observability_buckets == null
    error_message = "выход observability_buckets — null"
  }
}

# Журналы и трассы — в рабочем пуле кластера, без блокировки объектов и
# версионирования: срок хранения задают compactor Loki и Tempo.
run "observability_buckets" {
  command = plan

  variables {
    observability_buckets = {
      logs   = "alveola-logs-prod"
      traces = "alveola-traces-prod"
    }
  }

  assert {
    condition     = aws_s3_bucket.logs[0].bucket == "alveola-logs-prod" && aws_s3_bucket.traces[0].bucket == "alveola-traces-prod"
    error_message = "имена бакетов журналов и трассы"
  }
  assert {
    condition     = aws_s3_bucket.logs[0].object_lock_enabled != true && aws_s3_bucket.traces[0].object_lock_enabled != true
    error_message = "без блокировки объектов: compactor удаляет по сроку"
  }
  assert {
    condition     = output.observability_buckets.region == "ru-6"
    error_message = "бакеты — в пуле кластера"
  }
}

run "bad_bucket_name_rejected" {
  command = plan

  variables {
    observability_buckets = {
      logs   = "Alveola_Logs"
      traces = "alveola-traces-prod"
    }
  }

  expect_failures = [var.observability_buckets]
}
