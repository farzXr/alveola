variable "selectel_domain_name" {
  description = "Номер аккаунта Selectel"
  type        = string
}

variable "selectel_username" {
  description = "Сервисный пользователь Selectel с ролью администратора проекта"
  type        = string
}

variable "selectel_password" {
  description = "Пароль сервисного пользователя (TF_VAR_selectel_password)"
  type        = string
  sensitive   = true
}

variable "project_id" {
  description = "Проект Selectel staging"
  type        = string
}
