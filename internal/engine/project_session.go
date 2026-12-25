package engine

type evaluatedModule struct {
	exports        []RuntimeEntry
	exportedTypes  map[string]ResolvedType
	exportType     TypeAnalysis
	bundle         *RuntimeBundle
	state          *EvaluationState
	declaredParams map[string]struct{}
	inTargetSet    bool
}

// ProjectSessionは一回のプロジェクト評価で共有するモジュールキャッシュと型解析状態を保持します。
type ProjectSession struct {
	evaluated          map[string]*evaluatedModule
	runtimeExports     map[string]TypeAnalysis
	runtimeCache       map[string][]RuntimeEntry
	runtimeTypes       map[string]map[string]ResolvedType
	analysis           *TypeAnalysisContext
	operationDependent bool
}

func newProjectSession() *ProjectSession {
	return &ProjectSession{
		evaluated:      make(map[string]*evaluatedModule),
		runtimeExports: make(map[string]TypeAnalysis),
		runtimeCache:   make(map[string][]RuntimeEntry),
		runtimeTypes:   make(map[string]map[string]ResolvedType),
		analysis:       &TypeAnalysisContext{},
	}
}
