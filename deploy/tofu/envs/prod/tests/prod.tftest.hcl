# План prod без облака (R2.1.1): поставщики — заглушки, проверяется сборка
# окружения из модуля, а не API Selectel. Запуск: make lint-tofu.

mock_provider "selectel" {}

mock_provider "aws" {
  alias = "objects"
}

mock_provider "aws" {
  alias = "backup"
}

variables {
  selectel_domain_name = "123456"
  selectel_username    = "alveola-tofu"
  selectel_password    = "test"
  project_id           = "a07abc12310546f1b9291ab3013a7d75"
}

run "plan" {
  command = plan

  assert {
    condition     = length(module.cluster.nodegroups) == 3
    error_message = "prod — три группы узлов"
  }
  assert {
    condition     = toset(keys(module.cluster.nodegroups)) == toset(["ru-6a", "ru-6b", "ru-6c"])
    error_message = "группы prod — в сегментах ru-6"
  }
  assert {
    condition     = module.cluster.buckets.backups == "alveola-backups-prod"
    error_message = "бакет копий prod"
  }
  assert {
    condition     = module.cluster.observability_buckets.logs == "alveola-logs-prod" && module.cluster.observability_buckets.traces == "alveola-traces-prod"
    error_message = "бакеты журналов и трасс prod (R2.6.1)"
  }
}
