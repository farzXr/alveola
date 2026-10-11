// Единственный экземпляр клиента API в приложении. Экраны вызывают его
// внутри queryFn и mutationFn TanStack Query:
//
//   useQuery({ queryKey: [...], queryFn: () => unwrap(api.GET('/organizations/{orgId}/devices', { params })) })
import { createApiClient } from '@alveola/api-client';

export const api = createApiClient();
