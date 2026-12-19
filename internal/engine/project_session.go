package engine

// ProjectSessionは一回のプロジェクト評価で共有するモジュールキャッシュと型解析状態を保持します。
type ProjectSession struct {
	runtimeExports     map[string]TypeAnalysis
	runtimeCache       map[string][]RuntimeEntry
	runtimeTypes       map[string]map[string]ResolvedType
	analysis           *TypeAnalysisContext
	operationDependent bool
}

func newProjectSession() *ProjectSession {
	return &ProjectSession{
		runtimeExports: make(map[string]TypeAnalysis),
		runtimeCache:   make(map[string][]RuntimeEntry),
		runtimeTypes:   make(map[string]map[string]ResolvedType),
		analysis:       &TypeAnalysisContext{},
	}
}
