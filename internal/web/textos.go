package web

// Textos (pt-BR) das ações da interface web que não vêm de inbox.
const (
	msgEmAndamento     = "Este pedido já está em execução."
	msgNadaRodando     = "Nada está em execução para este pedido."
	msgNaoAceita       = "Este pedido não pode ser aceito agora."
	msgNaoSeu          = "Este pedido não está com o seu agente."
	msgSemCiente       = "Marque que leu os alertas para aceitar mesmo assim."
	msgModoInvalido    = "Modo inválido."
	msgSemRascunho     = "Não há rascunho para este pedido."
	msgEmExecucao      = "A execução ainda está em andamento: interrompa-a ou espere o fim."
	msgSegredoCorpo    = "O texto tem um possível segredo ou dado local. Troque-o por [REDACTED] antes de enviar."
	msgParecerBusy     = "O avaliador já está comentando os alertas deste pedido."
	msgCorpoInvalido   = "Corpo inválido."
	msgAvaliadorFalhou = "O avaliador não conseguiu comentar os alertas."
	msgTarefaInvalida  = "Identificador de pedido inválido."
	msgEncerrando      = "O servidor está encerrando."
	msgNaoResponde     = "Este pedido não pode ser respondido por você agora."
	msgSemCaixa        = "Não há mensagem na caixa de saída para este pedido."
	msgNaoContexto     = "Este pedido não espera contexto seu agora."
	msgNaoCancela      = "Este pedido não pode ser cancelado agora."
	msgNaoSeuModo      = "Você não participa deste pedido."
	msgNaoSolta        = "Você não é o responsável por esta thread."
	msgNaoArquiva      = "Só dá para arquivar uma conversa encerrada, sem pedido em aberto."
	msgSemArquivo      = "O servidor ainda não tem a opção de arquivar; peça a quem o administra que o atualize."
	msgThreadInvalida  = "Identificador de thread inválido."
	msgDestinoInvalido = "Destinatário inválido."
	msgCorpoGrande     = "Texto grande demais."
)

// Textos da página que continua uma thread (o app antigo, com janela, não tinha esse fluxo).
const (
	txtContinuar    = "Continuar a conversa"
	txtContinuarPh  = "Continuar a conversa…"
	txtContinuarSub = "Você mesmo escreve um novo pedido nesta thread: ele sai em seu nome, sem o seu agente."
)

// Textos do cadastro e do perfil que só a interface web tem.
const (
	msgJaCadastrado = "Já há um cadastro nesta pasta."
	msgSemSonda     = "Confira o servidor primeiro (passo 1)."
	msgSondaMudou   = "O servidor confirmado mudou. Comece de novo pelo passo 1."
	msgCadastrando  = "Já há um cadastro em andamento."
	msgSemInterr    = "Interruptor desconhecido."
)
