# План staging без облака (R2.1.1): тот же модуль, пул ru-1.
# Запуск: make lint-tofu.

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
    condition     = keys(module.cluster.nodegroups) == ["ru-1a"]
    error_message = "staging — одна группа в ru-1a"
  }
  assert {
    condition     = module.cluster.buckets.backups == "alveola-backups-staging"
    error_message = "бакет копий staging"
  }
  assert {
    condition     = module.cluster.observability_buckets.logs == "alveola-logs-staging" && module.cluster.observability_buckets.traces == "alveola-traces-staging"
    error_message = "бакеты журналов и трасс staging (R2.6.1)"
  }
}
