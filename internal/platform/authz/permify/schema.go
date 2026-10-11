package permify

import _ "embed" // схема отношений встраивается в бинарь

// Schema — схема отношений Alveola на языке Permify: дословная копия
// блока раздела 1 authorization-model.md (совпадение проверяет
// TestSchema_MatchesAuthorizationModel). Её записывает в движок
// alveola migrate permify; встроенная реализация порта (authz.Embedded)
// вычисляет те же права по своим таблицам, и тест матрицы
// authorization-model.md, раздел 5, выполняется на обеих (R1.3.3).
//
//go:embed schema.perm
var Schema string

// Типы сущностей и субъектов схемы.
const (
	TypeUser         = "user"
	TypeOrganization = "organization"
	TypeSite         = "site"
	TypeDevice       = "device"
)

// Отношения схемы. Роли — отношения с именами ролей в нижнем регистре
// (owner, admin, operator, viewer); организация площадки и устройства —
// отношение organization, площадка устройства — site.
const (
	RelOwner        = "owner"
	RelAdmin        = "admin"
	RelOperator     = "operator"
	RelViewer       = "viewer"
	RelOrganization = "organization"
	RelSite         = "site"
)

// relations — отношения каждого типа сущности и допустимый тип субъекта
// (раздел 1 authorization-model.md). По ним кортеж проверяется до
// отправки (Validate): Permify отвечает на неизвестный тип тем же кодом
// 404, что и на неизвестного арендатора, и по ответу движка постоянный
// дефект записи не отличить от временного отказа.
var relations = map[string]map[string]string{
	TypeOrganization: {RelOwner: TypeUser, RelAdmin: TypeUser, RelOperator: TypeUser, RelViewer: TypeUser},
	TypeSite: {
		RelOrganization: TypeOrganization,
		RelAdmin:        TypeUser, RelOperator: TypeUser, RelViewer: TypeUser,
	},
	TypeDevice: {RelOrganization: TypeOrganization, RelSite: TypeSite},
}

// permissions — права каждого типа сущности (раздел 1).
var permissions = map[string][]string{
	TypeOrganization: {"manage_billing", "administer", "operate", "view", "manage_members", "manage_sites"},
	TypeSite:         {"administer", "operate", "view"},
	TypeDevice:       {"manage", "acknowledge", "view"},
}

// HasEntity сообщает, объявлен ли тип сущности entityType в схеме.
func HasEntity(entityType string) bool {
	_, ok := relations[entityType]
	return ok
}

// HasPermission сообщает, объявлено ли право permission у типа сущности
// entityType. Проверка необъявленного права в Permify — ошибка 404, а
// по смыслу порта authz — отказ без обращения к движку.
func HasPermission(entityType, permission string) bool {
	for _, p := range permissions[entityType] {
		if p == permission {
			return true
		}
	}
	return false
}
