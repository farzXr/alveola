# staging R2 (ОВ-6, R2.0.1; 11-cicd-and-environments.md, раздел 4):
# кластер в ru-1 тем же модулем, которым при отказе ru-6 поднимается
# кластер восстановления (12-deployment-plan.md, раздел 6, шаг 2; учение —
# R2.8.3): состав пространств имён — как в prod, узлов меньше.
#
#   cd deploy/tofu/envs/staging
#   tofu init -backend-config=../backend.hcl
#   TF_VAR_selectel_password=… AWS_ACCESS_KEY_ID=… AWS_SECRET_ACCESS_KEY=… tofu plan
#
# Кластер восстановления — копия этого каталога с именем alveola-dr,
# ключом состояния dr/terraform.tfstate, профилем узлов prod
# (nodes_per_zone = 9 в одном сегменте) и бакетами prod: регион
# восстановления и есть ru-1, где лежат копии.
terraform {
  required_version = ">= 1.9.0"

  required_providers {
    selectel = {
      source  = "selectel/selectel"
      version = "~> 8.6.0"
    }
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.68.0"
    }
  }

  backend "s3" {
    key = "staging/terraform.tfstate"
  }
}

provider "selectel" {
  domain_name = var.selectel_domain_name
  username    = var.selectel_username
  password    = var.selectel_password
  auth_region = "ru-1"
  auth_url    = "https://cloud.api.selcloud.ru/identity/v3/"
}

# В staging рабочие объекты и копии — в одном пуле ru-1: отказ региона для
# синтетических данных не проектируется, но бакет копий всё равно с
# блокировкой объектов — учения восстановления идут по тем же правилам.
provider "aws" {
  alias  = "objects"
  region = "ru-1"
  endpoints {
    s3 = "https://s3.ru-1.storage.selcloud.ru"
  }
  skip_credentials_validation = true
  skip_region_validation      = true
  skip_requesting_account_id  = true
  skip_metadata_api_check     = true
}

provider "aws" {
  alias  = "backup"
  region = "ru-1"
  endpoints {
    s3 = "https://s3.ru-1.storage.selcloud.ru"
  }
  skip_credentials_validation = true
  skip_region_validation      = true
  skip_requesting_account_id  = true
  skip_metadata_api_check     = true
}

module "cluster" {
  source = "../../modules/cluster"

  providers = {
    aws.objects = aws.objects
    aws.backup  = aws.backup
  }

  name       = "alveola-staging"
  project_id = var.project_id
  region     = "ru-1"
  # Три мастера, как у кластера восстановления, который поднимается этим
  # же модулем: базовый тип с одним мастером проверял бы не тот кластер.
  cluster_type = "HIGH_AVAILABILITY"
  zones        = ["ru-1a"]
  # По одному узлу на экземпляр кластерного компонента
  # (11-cicd-and-environments.md, раздел 4): три узла 4 vCPU / 16 ГБ, как у
  # staging R0–R1 (R0.0.4).
  node = {
    cpus      = 4
    ram_mb    = 16384
    volume_gb = 50
  }
  nodes_per_zone = 3
  backup_region  = "ru-1"
  buckets = {
    backups  = "alveola-backups-staging"
    firmware = "alveola-firmware-staging"
    exports  = "alveola-exports-staging"
  }
  # Журналы Loki и трассы Tempo (R2.6.1, deploy/observability).
  observability_buckets = {
    logs   = "alveola-logs-staging"
    traces = "alveola-traces-staging"
  }
}
