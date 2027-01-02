export namespace desktop {
	
	export class FeedbackItem {
	    target: string;
	    text: string;
	
	    static createFrom(source: any = {}) {
	        return new FeedbackItem(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.target = source["target"];
	        this.text = source["text"];
	    }
	}
	export class FeedbackRequest {
	    round: number;
	    items: FeedbackItem[];
	
	    static createFrom(source: any = {}) {
	        return new FeedbackRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.round = source["round"];
	        this.items = this.convertValues(source["items"], FeedbackItem);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class InputAnswer {
	    inputId: string;
	    runId: string;
	    stepId: string;
	    round: number;
	    answer: string;
	
	    static createFrom(source: any = {}) {
	        return new InputAnswer(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.inputId = source["inputId"];
	        this.runId = source["runId"];
	        this.stepId = source["stepId"];
	        this.round = source["round"];
	        this.answer = source["answer"];
	    }
	}
	export class PlanTitle {
	    task: domain.TaskSpec;
	    branching?: domain.BranchPlan;
	
	    static createFrom(source: any = {}) {
	        return new PlanTitle(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.task = this.convertValues(source["task"], domain.TaskSpec);
	        this.branching = this.convertValues(source["branching"], domain.BranchPlan);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class RerunRequest {
	    round: number;
	    workflow: string;
	    startOver: boolean;
	    discard: boolean;
	    changes: string[];
	
	    static createFrom(source: any = {}) {
	        return new RerunRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.round = source["round"];
	        this.workflow = source["workflow"];
	        this.startOver = source["startOver"];
	        this.discard = source["discard"];
	        this.changes = source["changes"];
	    }
	}
	export class ResumeRequest {
	    round: number;
	    discard: boolean;
	    changes: string[];
	
	    static createFrom(source: any = {}) {
	        return new ResumeRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.round = source["round"];
	        this.discard = source["discard"];
	        this.changes = source["changes"];
	    }
	}
	export class WorkflowRequest {
	    projectId: string;
	    title?: string;
	    objective: string;
	    acceptanceCriteria: string[];
	    constraints: string[];
	    labels?: string[];
	    kind: string;
	    sourceKind: string;
	    sourceReference?: string;
	    ruleName?: string;
	    restaff?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new WorkflowRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.projectId = source["projectId"];
	        this.title = source["title"];
	        this.objective = source["objective"];
	        this.acceptanceCriteria = source["acceptanceCriteria"];
	        this.constraints = source["constraints"];
	        this.labels = source["labels"];
	        this.kind = source["kind"];
	        this.sourceKind = source["sourceKind"];
	        this.sourceReference = source["sourceReference"];
	        this.ruleName = source["ruleName"];
	        this.restaff = source["restaff"];
	    }
	}

}

export namespace domain {
	
	export class AccessEdit {
	    field: string;
	    note: string;
	    widens?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new AccessEdit(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.field = source["field"];
	        this.note = source["note"];
	        this.widens = source["widens"];
	    }
	}
	export class BranchPlan {
	    worktree: boolean;
	    branch?: string;
	    base: string;
	    root?: string;
	    cleanup: string;
	    maxLength?: number;
	    proposed?: Record<string, string>;
	    notes?: string[];
	
	    static createFrom(source: any = {}) {
	        return new BranchPlan(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.worktree = source["worktree"];
	        this.branch = source["branch"];
	        this.base = source["base"];
	        this.root = source["root"];
	        this.cleanup = source["cleanup"];
	        this.maxLength = source["maxLength"];
	        this.proposed = source["proposed"];
	        this.notes = source["notes"];
	    }
	}
	export class Budget {
	    wallTimeSeconds: number;
	    maxTurns?: number;
	    maxOutputBytes?: number;
	    maxCostCents?: number;
	
	    static createFrom(source: any = {}) {
	        return new Budget(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.wallTimeSeconds = source["wallTimeSeconds"];
	        this.maxTurns = source["maxTurns"];
	        this.maxOutputBytes = source["maxOutputBytes"];
	        this.maxCostCents = source["maxCostCents"];
	    }
	}
	export class ComplexityAssessment {
	    score: number;
	    rationale: string;
	    signals?: string[];
	
	    static createFrom(source: any = {}) {
	        return new ComplexityAssessment(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.score = source["score"];
	        this.rationale = source["rationale"];
	        this.signals = source["signals"];
	    }
	}
	export class JevPick {
	    agent: string;
	    probability?: number;
	    confidence?: number;
	    runnerUp?: string;
	    runnerUpProbability?: number;
	    complexityConfidence?: number;
	    model: string;
	    unsure?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new JevPick(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.agent = source["agent"];
	        this.probability = source["probability"];
	        this.confidence = source["confidence"];
	        this.runnerUp = source["runnerUp"];
	        this.runnerUpProbability = source["runnerUpProbability"];
	        this.complexityConfidence = source["complexityConfidence"];
	        this.model = source["model"];
	        this.unsure = source["unsure"];
	    }
	}
	export class ModelSelection {
	    model: string;
	    reasoningEffort?: string;
	    policyVersion?: number;
	    source: string;
	    rationale: string;
	
	    static createFrom(source: any = {}) {
	        return new ModelSelection(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.model = source["model"];
	        this.reasoningEffort = source["reasoningEffort"];
	        this.policyVersion = source["policyVersion"];
	        this.source = source["source"];
	        this.rationale = source["rationale"];
	    }
	}
	export class SourceSnapshot {
	    source: string;
	    version: string;
	    // Go type: time
	    fetchedAt: any;
	    cached?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SourceSnapshot(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.source = source["source"];
	        this.version = source["version"];
	        this.fetchedAt = this.convertValues(source["fetchedAt"], null);
	        this.cached = source["cached"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class StepAccess {
	    permission?: string;
	    commands?: string[][];
	    allowedPaths?: string[];
	
	    static createFrom(source: any = {}) {
	        return new StepAccess(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.permission = source["permission"];
	        this.commands = source["commands"];
	        this.allowedPaths = source["allowedPaths"];
	    }
	}
	export class StepOrigin {
	    stage?: string;
	    groups?: string[];
	    scope: string;
	    file?: string;
	    overrides?: string[];
	
	    static createFrom(source: any = {}) {
	        return new StepOrigin(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.stage = source["stage"];
	        this.groups = source["groups"];
	        this.scope = source["scope"];
	        this.file = source["file"];
	        this.overrides = source["overrides"];
	    }
	}
	export class TaskSource {
	    kind: string;
	    reference?: string;
	    repository?: string;
	
	    static createFrom(source: any = {}) {
	        return new TaskSource(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.kind = source["kind"];
	        this.reference = source["reference"];
	        this.repository = source["repository"];
	    }
	}
	export class TaskSpec {
	    version: number;
	    id: string;
	    kind: string;
	    title?: string;
	    objective: string;
	    source: TaskSource;
	    acceptanceCriteria: string[];
	    constraints?: string[];
	    labels?: string[];
	    repository: string;
	    priority: number;
	    budget: Budget;
	    metadata?: Record<string, string>;
	
	    static createFrom(source: any = {}) {
	        return new TaskSpec(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.version = source["version"];
	        this.id = source["id"];
	        this.kind = source["kind"];
	        this.title = source["title"];
	        this.objective = source["objective"];
	        this.source = this.convertValues(source["source"], TaskSource);
	        this.acceptanceCriteria = source["acceptanceCriteria"];
	        this.constraints = source["constraints"];
	        this.labels = source["labels"];
	        this.repository = source["repository"];
	        this.priority = source["priority"];
	        this.budget = this.convertValues(source["budget"], Budget);
	        this.metadata = source["metadata"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class WorkflowStep {
	    id: string;
	    title: string;
	    kind: string;
	    dependsOn?: string[];
	    runtime?: string;
	    agent?: string;
	    prompt?: string;
	    complexity?: ComplexityAssessment;
	    modelSelection?: ModelSelection;
	    permission: string;
	    selectedSkills?: string[];
	    allowedPaths?: string[];
	    commands?: string[][];
	    continueOnFailure?: boolean;
	    expectedOutputs?: string[];
	    budget: Budget;
	    metadata?: Record<string, string>;
	    review?: boolean;
	    onFailure?: string;
	    feedbackTarget?: string;
	    maxRounds?: number;
	    systemExitCodes?: number[];
	    mcpServers?: string[];
	    userMcp?: string[];
	    trackerKinds?: string[];
	    accessEdits?: AccessEdit[];
	    ruleAccess?: StepAccess;
	    from?: StepOrigin;
	    staffedBy?: string;
	    staffedRuntime?: string;
	    jev?: JevPick;
	
	    static createFrom(source: any = {}) {
	        return new WorkflowStep(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.title = source["title"];
	        this.kind = source["kind"];
	        this.dependsOn = source["dependsOn"];
	        this.runtime = source["runtime"];
	        this.agent = source["agent"];
	        this.prompt = source["prompt"];
	        this.complexity = this.convertValues(source["complexity"], ComplexityAssessment);
	        this.modelSelection = this.convertValues(source["modelSelection"], ModelSelection);
	        this.permission = source["permission"];
	        this.selectedSkills = source["selectedSkills"];
	        this.allowedPaths = source["allowedPaths"];
	        this.commands = source["commands"];
	        this.continueOnFailure = source["continueOnFailure"];
	        this.expectedOutputs = source["expectedOutputs"];
	        this.budget = this.convertValues(source["budget"], Budget);
	        this.metadata = source["metadata"];
	        this.review = source["review"];
	        this.onFailure = source["onFailure"];
	        this.feedbackTarget = source["feedbackTarget"];
	        this.maxRounds = source["maxRounds"];
	        this.systemExitCodes = source["systemExitCodes"];
	        this.mcpServers = source["mcpServers"];
	        this.userMcp = source["userMcp"];
	        this.trackerKinds = source["trackerKinds"];
	        this.accessEdits = this.convertValues(source["accessEdits"], AccessEdit);
	        this.ruleAccess = this.convertValues(source["ruleAccess"], StepAccess);
	        this.from = this.convertValues(source["from"], StepOrigin);
	        this.staffedBy = source["staffedBy"];
	        this.staffedRuntime = source["staffedRuntime"];
	        this.jev = this.convertValues(source["jev"], JevPick);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class WorkflowSpec {
	    version: number;
	    id: string;
	    taskId: string;
	    defaultRuntime: string;
	    routingPolicyVersion?: number;
	    ruleName?: string;
	    orchestrated?: boolean;
	    maxConcurrency: number;
	    steps: WorkflowStep[];
	    branching?: BranchPlan;
	    mcpServerDigests?: Record<string, string>;
	    stageDigests?: Record<string, string>;
	    userMcp?: Record<string, Array<string>>;
	    trackerKinds?: string[];
	    sources?: SourceSnapshot[];
	    // Go type: time
	    createdAt: any;
	
	    static createFrom(source: any = {}) {
	        return new WorkflowSpec(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.version = source["version"];
	        this.id = source["id"];
	        this.taskId = source["taskId"];
	        this.defaultRuntime = source["defaultRuntime"];
	        this.routingPolicyVersion = source["routingPolicyVersion"];
	        this.ruleName = source["ruleName"];
	        this.orchestrated = source["orchestrated"];
	        this.maxConcurrency = source["maxConcurrency"];
	        this.steps = this.convertValues(source["steps"], WorkflowStep);
	        this.branching = this.convertValues(source["branching"], BranchPlan);
	        this.mcpServerDigests = source["mcpServerDigests"];
	        this.stageDigests = source["stageDigests"];
	        this.userMcp = source["userMcp"];
	        this.trackerKinds = source["trackerKinds"];
	        this.sources = this.convertValues(source["sources"], SourceSnapshot);
	        this.createdAt = this.convertValues(source["createdAt"], null);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace engine {
	
	export class AgentLocations {
	    repository?: string;
	    global?: string;
	
	    static createFrom(source: any = {}) {
	        return new AgentLocations(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.repository = source["repository"];
	        this.global = source["global"];
	    }
	}
	export class WriteAccess {
	    status: string;
	    detail: string;
	
	    static createFrom(source: any = {}) {
	        return new WriteAccess(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.status = source["status"];
	        this.detail = source["detail"];
	    }
	}
	export class ProviderAuthentication {
	    provider: string;
	    authenticated: boolean;
	    account?: string;
	    detail: string;
	    write?: WriteAccess;
	
	    static createFrom(source: any = {}) {
	        return new ProviderAuthentication(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.provider = source["provider"];
	        this.authenticated = source["authenticated"];
	        this.account = source["account"];
	        this.detail = source["detail"];
	        this.write = this.convertValues(source["write"], WriteAccess);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Authentication {
	    github: ProviderAuthentication;
	    claude: ProviderAuthentication;
	    antigravity: ProviderAuthentication;
	    grok: ProviderAuthentication;
	    linear: ProviderAuthentication;
	
	    static createFrom(source: any = {}) {
	        return new Authentication(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.github = this.convertValues(source["github"], ProviderAuthentication);
	        this.claude = this.convertValues(source["claude"], ProviderAuthentication);
	        this.antigravity = this.convertValues(source["antigravity"], ProviderAuthentication);
	        this.grok = this.convertValues(source["grok"], ProviderAuthentication);
	        this.linear = this.convertValues(source["linear"], ProviderAuthentication);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class BranchDeletion {
	    branch: string;
	    commit: string;
	    unique: number;
	    worktree?: string;
	
	    static createFrom(source: any = {}) {
	        return new BranchDeletion(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.branch = source["branch"];
	        this.commit = source["commit"];
	        this.unique = source["unique"];
	        this.worktree = source["worktree"];
	    }
	}
	export class BranchOutcome {
	    runId: string;
	    name: string;
	    commit?: string;
	    unique: number;
	    deleted: boolean;
	    reason?: string;
	
	    static createFrom(source: any = {}) {
	        return new BranchOutcome(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.runId = source["runId"];
	        this.name = source["name"];
	        this.commit = source["commit"];
	        this.unique = source["unique"];
	        this.deleted = source["deleted"];
	        this.reason = source["reason"];
	    }
	}
	export class BranchPreview {
	    projectId: string;
	    name: string;
	    commit: string;
	    unique: number;
	    deletable: boolean;
	    reason?: string;
	
	    static createFrom(source: any = {}) {
	        return new BranchPreview(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.projectId = source["projectId"];
	        this.name = source["name"];
	        this.commit = source["commit"];
	        this.unique = source["unique"];
	        this.deletable = source["deletable"];
	        this.reason = source["reason"];
	    }
	}
	export class BranchStatus {
	    name: string;
	    upstream?: string;
	    state: string;
	    ahead: number;
	    behind: number;
	    behindBase: number;
	    isBase?: boolean;
	    commit: string;
	    committedAt: string;
	    checkedOut?: string;
	    main?: boolean;
	    dirty?: boolean;
	    updatable: boolean;
	    reason?: string;
	    unique: number;
	    deletable: boolean;
	    deleteReason?: string;
	
	    static createFrom(source: any = {}) {
	        return new BranchStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.upstream = source["upstream"];
	        this.state = source["state"];
	        this.ahead = source["ahead"];
	        this.behind = source["behind"];
	        this.behindBase = source["behindBase"];
	        this.isBase = source["isBase"];
	        this.commit = source["commit"];
	        this.committedAt = source["committedAt"];
	        this.checkedOut = source["checkedOut"];
	        this.main = source["main"];
	        this.dirty = source["dirty"];
	        this.updatable = source["updatable"];
	        this.reason = source["reason"];
	        this.unique = source["unique"];
	        this.deletable = source["deletable"];
	        this.deleteReason = source["deleteReason"];
	    }
	}
	export class BranchUpdate {
	    branch: string;
	    upstream: string;
	    from: string;
	    to: string;
	    checkedOut?: string;
	    kept?: number;
	    settled?: string[];
	
	    static createFrom(source: any = {}) {
	        return new BranchUpdate(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.branch = source["branch"];
	        this.upstream = source["upstream"];
	        this.from = source["from"];
	        this.to = source["to"];
	        this.checkedOut = source["checkedOut"];
	        this.kept = source["kept"];
	        this.settled = source["settled"];
	    }
	}
	export class SettingsShare {
	    mode: string;
	    base: string;
	    commit: string;
	    files: string[];
	    branch?: string;
	    url?: string;
	    pullRequest?: boolean;
	    updated?: BranchUpdate;
	    note?: string;
	
	    static createFrom(source: any = {}) {
	        return new SettingsShare(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.mode = source["mode"];
	        this.base = source["base"];
	        this.commit = source["commit"];
	        this.files = source["files"];
	        this.branch = source["branch"];
	        this.url = source["url"];
	        this.pullRequest = source["pullRequest"];
	        this.updated = this.convertValues(source["updated"], BranchUpdate);
	        this.note = source["note"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SettingsChange {
	    path: string;
	    kind: string;
	    onBase?: boolean;
	    conflict?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SettingsChange(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.kind = source["kind"];
	        this.onBase = source["onBase"];
	        this.conflict = source["conflict"];
	    }
	}
	export class SettingsStatus {
	    baseRef?: string;
	    changes: SettingsChange[];
	    digest?: string;
	    shareable: boolean;
	    reason?: string;
	    sharedOn?: string;
	
	    static createFrom(source: any = {}) {
	        return new SettingsStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.baseRef = source["baseRef"];
	        this.changes = this.convertValues(source["changes"], SettingsChange);
	        this.digest = source["digest"];
	        this.shareable = source["shareable"];
	        this.reason = source["reason"];
	        this.sharedOn = source["sharedOn"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SyncStatus {
	    repository: string;
	    hasOrigin: boolean;
	    origin?: string;
	    base?: string;
	    baseRef?: string;
	    fetchedAt?: string;
	    branches: BranchStatus[];
	    truncated?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SyncStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.repository = source["repository"];
	        this.hasOrigin = source["hasOrigin"];
	        this.origin = source["origin"];
	        this.base = source["base"];
	        this.baseRef = source["baseRef"];
	        this.fetchedAt = source["fetchedAt"];
	        this.branches = this.convertValues(source["branches"], BranchStatus);
	        this.truncated = source["truncated"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Branches {
	    projectId: string;
	    sync: SyncStatus;
	    settings?: SettingsStatus;
	    fetchError?: string;
	    update?: BranchUpdate;
	    deleted?: BranchDeletion;
	    shared?: SettingsShare;
	
	    static createFrom(source: any = {}) {
	        return new Branches(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.projectId = source["projectId"];
	        this.sync = this.convertValues(source["sync"], SyncStatus);
	        this.settings = this.convertValues(source["settings"], SettingsStatus);
	        this.fetchError = source["fetchError"];
	        this.update = this.convertValues(source["update"], BranchUpdate);
	        this.deleted = this.convertValues(source["deleted"], BranchDeletion);
	        this.shared = this.convertValues(source["shared"], SettingsShare);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Capability {
	    id: string;
	    label: string;
	    extension: string;
	
	    static createFrom(source: any = {}) {
	        return new Capability(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.label = source["label"];
	        this.extension = source["extension"];
	    }
	}
	export class ProductInfo {
	    name: string;
	    version: string;
	    inkuna: boolean;
	
	    static createFrom(source: any = {}) {
	        return new ProductInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.version = source["version"];
	        this.inkuna = source["inkuna"];
	    }
	}
	export class Capabilities {
	    product: ProductInfo;
	    capabilities: Capability[];
	
	    static createFrom(source: any = {}) {
	        return new Capabilities(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.product = this.convertValues(source["product"], ProductInfo);
	        this.capabilities = this.convertValues(source["capabilities"], Capability);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class Check {
	    id: string;
	    executionId: string;
	    stepId: string;
	    stepRunId: string;
	    stepTitle?: string;
	    position: number;
	    argv: string[];
	    status: string;
	    exitCode?: number;
	    // Go type: time
	    startedAt?: any;
	    // Go type: time
	    finishedAt?: any;
	    durationMs: number;
	    logDigest?: string;
	    logBytes: number;
	    logCut?: boolean;
	    error?: string;
	
	    static createFrom(source: any = {}) {
	        return new Check(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.executionId = source["executionId"];
	        this.stepId = source["stepId"];
	        this.stepRunId = source["stepRunId"];
	        this.stepTitle = source["stepTitle"];
	        this.position = source["position"];
	        this.argv = source["argv"];
	        this.status = source["status"];
	        this.exitCode = source["exitCode"];
	        this.startedAt = this.convertValues(source["startedAt"], null);
	        this.finishedAt = this.convertValues(source["finishedAt"], null);
	        this.durationMs = source["durationMs"];
	        this.logDigest = source["logDigest"];
	        this.logBytes = source["logBytes"];
	        this.logCut = source["logCut"];
	        this.error = source["error"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class CheckLog {
	    text: string;
	    offset: number;
	    end: number;
	    reset: boolean;
	    running: boolean;
	    cut: boolean;
	    bytes: number;
	
	    static createFrom(source: any = {}) {
	        return new CheckLog(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.text = source["text"];
	        this.offset = source["offset"];
	        this.end = source["end"];
	        this.reset = source["reset"];
	        this.running = source["running"];
	        this.cut = source["cut"];
	        this.bytes = source["bytes"];
	    }
	}
	export class Comment {
	    id: string;
	    threadId: string;
	    body: string;
	    target: string;
	    state: string;
	    round?: number;
	    item?: string;
	    status?: string;
	    note?: string;
	    excerpt?: string;
	    // Go type: time
	    createdAt: any;
	    // Go type: time
	    updatedAt: any;
	
	    static createFrom(source: any = {}) {
	        return new Comment(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.threadId = source["threadId"];
	        this.body = source["body"];
	        this.target = source["target"];
	        this.state = source["state"];
	        this.round = source["round"];
	        this.item = source["item"];
	        this.status = source["status"];
	        this.note = source["note"];
	        this.excerpt = source["excerpt"];
	        this.createdAt = this.convertValues(source["createdAt"], null);
	        this.updatedAt = this.convertValues(source["updatedAt"], null);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class CommentDraft {
	    id?: string;
	    threadId?: string;
	    path?: string;
	    side?: string;
	    line?: number;
	    endLine?: number;
	    commit?: string;
	    body: string;
	    target: string;
	
	    static createFrom(source: any = {}) {
	        return new CommentDraft(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.threadId = source["threadId"];
	        this.path = source["path"];
	        this.side = source["side"];
	        this.line = source["line"];
	        this.endLine = source["endLine"];
	        this.commit = source["commit"];
	        this.body = source["body"];
	        this.target = source["target"];
	    }
	}
	export class CommentThread {
	    id: string;
	    path: string;
	    side: string;
	    line: number;
	    endLine: number;
	    round: number;
	    state: string;
	    resolvedBy?: string;
	    outdated?: boolean;
	    outdatedRound?: number;
	    unplaced?: boolean;
	    comments: Comment[];
	
	    static createFrom(source: any = {}) {
	        return new CommentThread(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.path = source["path"];
	        this.side = source["side"];
	        this.line = source["line"];
	        this.endLine = source["endLine"];
	        this.round = source["round"];
	        this.state = source["state"];
	        this.resolvedBy = source["resolvedBy"];
	        this.outdated = source["outdated"];
	        this.outdatedRound = source["outdatedRound"];
	        this.unplaced = source["unplaced"];
	        this.comments = this.convertValues(source["comments"], Comment);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ReviewTarget {
	    id: string;
	    title: string;
	    agent: string;
	
	    static createFrom(source: any = {}) {
	        return new ReviewTarget(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.title = source["title"];
	        this.agent = source["agent"];
	    }
	}
	export class Comments {
	    threads: CommentThread[];
	    targets: ReviewTarget[];
	    refusal?: string;
	    to?: string;
	
	    static createFrom(source: any = {}) {
	        return new Comments(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.threads = this.convertValues(source["threads"], CommentThread);
	        this.targets = this.convertValues(source["targets"], ReviewTarget);
	        this.refusal = source["refusal"];
	        this.to = source["to"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Commit {
	    hash: string;
	    shortHash: string;
	    subject: string;
	    body?: string;
	    author: string;
	    date: string;
	    stepId?: string;
	    agent?: string;
	    external?: boolean;
	    merge?: boolean;
	    files: number;
	    additions: number;
	    deletions: number;
	
	    static createFrom(source: any = {}) {
	        return new Commit(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.hash = source["hash"];
	        this.shortHash = source["shortHash"];
	        this.subject = source["subject"];
	        this.body = source["body"];
	        this.author = source["author"];
	        this.date = source["date"];
	        this.stepId = source["stepId"];
	        this.agent = source["agent"];
	        this.external = source["external"];
	        this.merge = source["merge"];
	        this.files = source["files"];
	        this.additions = source["additions"];
	        this.deletions = source["deletions"];
	    }
	}
	export class Decision {
	    schemaVersion: number;
	    id: string;
	    run: string;
	    stage: string;
	    round: number;
	    kind: string;
	    state: string;
	    askedBy?: string;
	    question: string;
	    options?: string[];
	    asks?: string[];
	    target?: string;
	    verdict?: string;
	    answeredBy?: string;
	
	    static createFrom(source: any = {}) {
	        return new Decision(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.schemaVersion = source["schemaVersion"];
	        this.id = source["id"];
	        this.run = source["run"];
	        this.stage = source["stage"];
	        this.round = source["round"];
	        this.kind = source["kind"];
	        this.state = source["state"];
	        this.askedBy = source["askedBy"];
	        this.question = source["question"];
	        this.options = source["options"];
	        this.asks = source["asks"];
	        this.target = source["target"];
	        this.verdict = source["verdict"];
	        this.answeredBy = source["answeredBy"];
	    }
	}
	export class DefinitionUser {
	    project: string;
	    repository: string;
	    flows?: string[];
	    problem?: string;
	
	    static createFrom(source: any = {}) {
	        return new DefinitionUser(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.project = source["project"];
	        this.repository = source["repository"];
	        this.flows = source["flows"];
	        this.problem = source["problem"];
	    }
	}
	export class DeleteOptions {
	    removeWorktrees: boolean;
	    deleteBranches?: Record<string, any>;
	
	    static createFrom(source: any = {}) {
	        return new DeleteOptions(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.removeWorktrees = source["removeWorktrees"];
	        this.deleteBranches = source["deleteBranches"];
	    }
	}
	export class DroppedLink {
	    tracker: string;
	    id: string;
	    url?: string;
	
	    static createFrom(source: any = {}) {
	        return new DroppedLink(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.tracker = source["tracker"];
	        this.id = source["id"];
	        this.url = source["url"];
	    }
	}
	export class WorktreeOutcome {
	    runId: string;
	    path: string;
	    removed: boolean;
	    reason?: string;
	
	    static createFrom(source: any = {}) {
	        return new WorktreeOutcome(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.runId = source["runId"];
	        this.path = source["path"];
	        this.removed = source["removed"];
	        this.reason = source["reason"];
	    }
	}
	export class TableRows {
	    table: string;
	    rows: number;
	
	    static createFrom(source: any = {}) {
	        return new TableRows(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.table = source["table"];
	        this.rows = source["rows"];
	    }
	}
	export class TaskDeleteReport {
	    taskId: string;
	    runId?: string;
	    rows: TableRows[];
	    blobs: number;
	    blobBytes: number;
	    keptBlobs: number;
	    worktrees: WorktreeOutcome[];
	    branches: BranchOutcome[];
	    links: DroppedLink[];
	    problems?: string[];
	
	    static createFrom(source: any = {}) {
	        return new TaskDeleteReport(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.taskId = source["taskId"];
	        this.runId = source["runId"];
	        this.rows = this.convertValues(source["rows"], TableRows);
	        this.blobs = source["blobs"];
	        this.blobBytes = source["blobBytes"];
	        this.keptBlobs = source["keptBlobs"];
	        this.worktrees = this.convertValues(source["worktrees"], WorktreeOutcome);
	        this.branches = this.convertValues(source["branches"], BranchOutcome);
	        this.links = this.convertValues(source["links"], DroppedLink);
	        this.problems = source["problems"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class DeleteReport {
	    tasks: TaskDeleteReport[];
	
	    static createFrom(source: any = {}) {
	        return new DeleteReport(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.tasks = this.convertValues(source["tasks"], TaskDeleteReport);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class DiffFile {
	    path: string;
	    oldPath?: string;
	    status: string;
	    oldMode?: string;
	    newMode?: string;
	    similarity?: number;
	    binary?: boolean;
	    additions: number;
	    deletions: number;
	    generated?: boolean;
	    blob?: string;
	
	    static createFrom(source: any = {}) {
	        return new DiffFile(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.oldPath = source["oldPath"];
	        this.status = source["status"];
	        this.oldMode = source["oldMode"];
	        this.newMode = source["newMode"];
	        this.similarity = source["similarity"];
	        this.binary = source["binary"];
	        this.additions = source["additions"];
	        this.deletions = source["deletions"];
	        this.generated = source["generated"];
	        this.blob = source["blob"];
	    }
	}
	export class Diff {
	    from: string;
	    to: string;
	    files: DiffFile[];
	    additions: number;
	    deletions: number;
	
	    static createFrom(source: any = {}) {
	        return new Diff(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.from = source["from"];
	        this.to = source["to"];
	        this.files = this.convertValues(source["files"], DiffFile);
	        this.additions = source["additions"];
	        this.deletions = source["deletions"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class Span {
	    text: string;
	    class?: string;
	    changed?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Span(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.text = source["text"];
	        this.class = source["class"];
	        this.changed = source["changed"];
	    }
	}
	export class DiffLine {
	    kind: string;
	    old?: number;
	    new?: number;
	    text: string;
	    crlf?: boolean;
	    noNewline?: boolean;
	    spans?: Span[];
	
	    static createFrom(source: any = {}) {
	        return new DiffLine(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.kind = source["kind"];
	        this.old = source["old"];
	        this.new = source["new"];
	        this.text = source["text"];
	        this.crlf = source["crlf"];
	        this.noNewline = source["noNewline"];
	        this.spans = this.convertValues(source["spans"], Span);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class DiffScope {
	    kind: string;
	    commit?: string;
	    from?: string;
	    to?: string;
	
	    static createFrom(source: any = {}) {
	        return new DiffScope(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.kind = source["kind"];
	        this.commit = source["commit"];
	        this.from = source["from"];
	        this.to = source["to"];
	    }
	}
	export class DocLink {
	    kind: string;
	    path?: string;
	    url?: string;
	
	    static createFrom(source: any = {}) {
	        return new DocLink(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.kind = source["kind"];
	        this.path = source["path"];
	        this.url = source["url"];
	    }
	}
	export class Doc {
	    path: string;
	    title: string;
	    lastUpdated: string;
	    author: string;
	    tags: string[];
	    status: string;
	    problems?: string[];
	    links?: DocLink[];
	
	    static createFrom(source: any = {}) {
	        return new Doc(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.title = source["title"];
	        this.lastUpdated = source["lastUpdated"];
	        this.author = source["author"];
	        this.tags = source["tags"];
	        this.status = source["status"];
	        this.problems = source["problems"];
	        this.links = this.convertValues(source["links"], DocLink);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class DocContent {
	    doc: Doc;
	    markdown: string;
	
	    static createFrom(source: any = {}) {
	        return new DocContent(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.doc = this.convertValues(source["doc"], Doc);
	        this.markdown = source["markdown"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class DocFolder {
	    name: string;
	    path: string;
	    folders: DocFolder[];
	    docs: Doc[];
	
	    static createFrom(source: any = {}) {
	        return new DocFolder(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.path = source["path"];
	        this.folders = this.convertValues(source["folders"], DocFolder);
	        this.docs = this.convertValues(source["docs"], Doc);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class DocRead {
	    taskId: string;
	    stepId: string;
	    runId: string;
	    projectId: string;
	    agent: string;
	    runtime: string;
	    docsDir: string;
	    docPath: string;
	    tool: string;
	    // Go type: time
	    openedAt: any;
	
	    static createFrom(source: any = {}) {
	        return new DocRead(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.taskId = source["taskId"];
	        this.stepId = source["stepId"];
	        this.runId = source["runId"];
	        this.projectId = source["projectId"];
	        this.agent = source["agent"];
	        this.runtime = source["runtime"];
	        this.docsDir = source["docsDir"];
	        this.docPath = source["docPath"];
	        this.tool = source["tool"];
	        this.openedAt = this.convertValues(source["openedAt"], null);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Docs {
	    path: string;
	    tree: DocFolder;
	
	    static createFrom(source: any = {}) {
	        return new Docs(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.tree = this.convertValues(source["tree"], DocFolder);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class FieldError {
	    field: string;
	    message: string;
	
	    static createFrom(source: any = {}) {
	        return new FieldError(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.field = source["field"];
	        this.message = source["message"];
	    }
	}
	export class FileExcerpt {
	    lines: DiffLine[];
	    newTotal: number;
	
	    static createFrom(source: any = {}) {
	        return new FileExcerpt(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.lines = this.convertValues(source["lines"], DiffLine);
	        this.newTotal = source["newTotal"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Hunk {
	    header: string;
	    section?: string;
	    oldStart: number;
	    oldLines: number;
	    newStart: number;
	    newLines: number;
	    lines: DiffLine[];
	
	    static createFrom(source: any = {}) {
	        return new Hunk(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.header = source["header"];
	        this.section = source["section"];
	        this.oldStart = source["oldStart"];
	        this.oldLines = source["oldLines"];
	        this.newStart = source["newStart"];
	        this.newLines = source["newLines"];
	        this.lines = this.convertValues(source["lines"], DiffLine);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class FilePatch {
	    file: DiffFile;
	    from: string;
	    to: string;
	    language?: string;
	    hunks: Hunk[];
	    bytes: number;
	    lines: number;
	    newTotal?: number;
	    tooLarge?: boolean;
	    loadable?: boolean;
	    reason?: string;
	
	    static createFrom(source: any = {}) {
	        return new FilePatch(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.file = this.convertValues(source["file"], DiffFile);
	        this.from = source["from"];
	        this.to = source["to"];
	        this.language = source["language"];
	        this.hunks = this.convertValues(source["hunks"], Hunk);
	        this.bytes = source["bytes"];
	        this.lines = source["lines"];
	        this.newTotal = source["newTotal"];
	        this.tooLarge = source["tooLarge"];
	        this.loadable = source["loadable"];
	        this.reason = source["reason"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class KeptWorktree {
	    path: string;
	    projectId: string;
	    projectName?: string;
	    branch?: string;
	    taskId: string;
	    runId: string;
	    title: string;
	    reason: string;
	    keptAt: string;
	    bytes: number;
	
	    static createFrom(source: any = {}) {
	        return new KeptWorktree(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.projectId = source["projectId"];
	        this.projectName = source["projectName"];
	        this.branch = source["branch"];
	        this.taskId = source["taskId"];
	        this.runId = source["runId"];
	        this.title = source["title"];
	        this.reason = source["reason"];
	        this.keptAt = source["keptAt"];
	        this.bytes = source["bytes"];
	    }
	}
	
	export class Project {
	    id: string;
	    name: string;
	    repository: string;
	    defaultRuntime: string;
	    createdAt: string;
	    removedAt?: string;
	
	    static createFrom(source: any = {}) {
	        return new Project(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.repository = source["repository"];
	        this.defaultRuntime = source["defaultRuntime"];
	        this.createdAt = source["createdAt"];
	        this.removedAt = source["removedAt"];
	    }
	}
	export class ProjectRemoval {
	    project: Project;
	    deletedTasks: number;
	
	    static createFrom(source: any = {}) {
	        return new ProjectRemoval(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.project = this.convertValues(source["project"], Project);
	        this.deletedTasks = source["deletedTasks"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ProjectRemovalPreview {
	    projectId: string;
	    name: string;
	    repository: string;
	    refused?: string;
	    tasks: number;
	    runs: number;
	    worktrees: string[];
	
	    static createFrom(source: any = {}) {
	        return new ProjectRemovalPreview(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.projectId = source["projectId"];
	        this.name = source["name"];
	        this.repository = source["repository"];
	        this.refused = source["refused"];
	        this.tasks = source["tasks"];
	        this.runs = source["runs"];
	        this.worktrees = source["worktrees"];
	    }
	}
	export class SyncSummary {
	    hasOrigin: boolean;
	    origin?: string;
	    base?: string;
	    fetchedAt?: string;
	    checkout?: BranchStatus;
	    branches: number;
	    outOfSync: number;
	    noUpstream: number;
	
	    static createFrom(source: any = {}) {
	        return new SyncSummary(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.hasOrigin = source["hasOrigin"];
	        this.origin = source["origin"];
	        this.base = source["base"];
	        this.fetchedAt = source["fetchedAt"];
	        this.checkout = this.convertValues(source["checkout"], BranchStatus);
	        this.branches = source["branches"];
	        this.outOfSync = source["outOfSync"];
	        this.noUpstream = source["noUpstream"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ProjectSync {
	    projectId: string;
	    summary: SyncSummary;
	    fetched?: boolean;
	    fetchError?: string;
	
	    static createFrom(source: any = {}) {
	        return new ProjectSync(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.projectId = source["projectId"];
	        this.summary = this.convertValues(source["summary"], SyncSummary);
	        this.fetched = source["fetched"];
	        this.fetchError = source["fetchError"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class PullRequestCheck {
	    checked: number;
	    linked: number;
	    removed: string[];
	    problems?: string[];
	
	    static createFrom(source: any = {}) {
	        return new PullRequestCheck(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.checked = source["checked"];
	        this.linked = source["linked"];
	        this.removed = source["removed"];
	        this.problems = source["problems"];
	    }
	}
	export class RepositoryCandidate {
	    path: string;
	    name: string;
	    refused?: string;
	    restores?: string;
	
	    static createFrom(source: any = {}) {
	        return new RepositoryCandidate(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.name = source["name"];
	        this.refused = source["refused"];
	        this.restores = source["restores"];
	    }
	}
	
	export class RunUse {
	    calls: number;
	    costMicros: number;
	    unpriced?: number;
	
	    static createFrom(source: any = {}) {
	        return new RunUse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.calls = source["calls"];
	        this.costMicros = source["costMicros"];
	        this.unpriced = source["unpriced"];
	    }
	}
	export class RunLimits {
	    activeTimeMs?: number;
	    calls?: number;
	    costMicros?: number;
	
	    static createFrom(source: any = {}) {
	        return new RunLimits(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.activeTimeMs = source["activeTimeMs"];
	        this.calls = source["calls"];
	        this.costMicros = source["costMicros"];
	    }
	}
	export class Run {
	    schemaVersion: number;
	    id: string;
	    plan: string;
	    digest: string;
	    configurationHash?: string;
	    project: string;
	    task: string;
	    title: string;
	    state: string;
	    round: number;
	    nothingChecked?: string[];
	    waiting?: string[];
	    branch?: string;
	    // Go type: time
	    startedAt: any;
	    // Go type: time
	    finishedAt: any;
	    cost: event.Usage;
	    elapsedMs: number;
	    activeMs: number;
	    limits: RunLimits;
	    used: RunUse;
	    limited?: event.Limit;
	    lastEvent?: string;
	
	    static createFrom(source: any = {}) {
	        return new Run(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.schemaVersion = source["schemaVersion"];
	        this.id = source["id"];
	        this.plan = source["plan"];
	        this.digest = source["digest"];
	        this.configurationHash = source["configurationHash"];
	        this.project = source["project"];
	        this.task = source["task"];
	        this.title = source["title"];
	        this.state = source["state"];
	        this.round = source["round"];
	        this.nothingChecked = source["nothingChecked"];
	        this.waiting = source["waiting"];
	        this.branch = source["branch"];
	        this.startedAt = this.convertValues(source["startedAt"], null);
	        this.finishedAt = this.convertValues(source["finishedAt"], null);
	        this.cost = this.convertValues(source["cost"], event.Usage);
	        this.elapsedMs = source["elapsedMs"];
	        this.activeMs = source["activeMs"];
	        this.limits = this.convertValues(source["limits"], RunLimits);
	        this.used = this.convertValues(source["used"], RunUse);
	        this.limited = this.convertValues(source["limited"], event.Limit);
	        this.lastEvent = source["lastEvent"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class WorktreePreview {
	    path: string;
	    bytes: number;
	    removable: boolean;
	    reason?: string;
	
	    static createFrom(source: any = {}) {
	        return new WorktreePreview(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.bytes = source["bytes"];
	        this.removable = source["removable"];
	        this.reason = source["reason"];
	    }
	}
	export class RunDeletePreview {
	    runId: string;
	    title: string;
	    state: string;
	    finishedAt?: string;
	    worktree?: WorktreePreview;
	    branch?: BranchPreview;
	
	    static createFrom(source: any = {}) {
	        return new RunDeletePreview(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.runId = source["runId"];
	        this.title = source["title"];
	        this.state = source["state"];
	        this.finishedAt = source["finishedAt"];
	        this.worktree = this.convertValues(source["worktree"], WorktreePreview);
	        this.branch = this.convertValues(source["branch"], BranchPreview);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	export class RuntimeChoice {
	    runtime: string;
	    help?: string;
	
	    static createFrom(source: any = {}) {
	        return new RuntimeChoice(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.runtime = source["runtime"];
	        this.help = source["help"];
	    }
	}
	export class RuntimeTest {
	    available: boolean;
	    path?: string;
	    version?: string;
	    detail?: string;
	
	    static createFrom(source: any = {}) {
	        return new RuntimeTest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.available = source["available"];
	        this.path = source["path"];
	        this.version = source["version"];
	        this.detail = source["detail"];
	    }
	}
	
	
	
	
	export class StorageUsage {
	    artifacts: number;
	    artifactBytes: number;
	    worktrees: number;
	    worktreeBytes: number;
	    kept: KeptWorktree[];
	    problems?: string[];
	
	    static createFrom(source: any = {}) {
	        return new StorageUsage(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.artifacts = source["artifacts"];
	        this.artifactBytes = source["artifactBytes"];
	        this.worktrees = source["worktrees"];
	        this.worktreeBytes = source["worktreeBytes"];
	        this.kept = this.convertValues(source["kept"], KeptWorktree);
	        this.problems = source["problems"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	
	export class TaskDeletePreview {
	    taskId: string;
	    projectId: string;
	    title: string;
	    refused?: string;
	    runs: RunDeletePreview[];
	
	    static createFrom(source: any = {}) {
	        return new TaskDeletePreview(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.taskId = source["taskId"];
	        this.projectId = source["projectId"];
	        this.title = source["title"];
	        this.refused = source["refused"];
	        this.runs = this.convertValues(source["runs"], RunDeletePreview);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class UserServer {
	    name: string;
	    source?: string;
	    transport?: string;
	    url?: string;
	    command?: string;
	    status: string;
	    detail?: string;
	    signIn?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new UserServer(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.source = source["source"];
	        this.transport = source["transport"];
	        this.url = source["url"];
	        this.command = source["command"];
	        this.status = source["status"];
	        this.detail = source["detail"];
	        this.signIn = source["signIn"];
	    }
	}
	export class ViewedFile {
	    path: string;
	    blob: string;
	
	    static createFrom(source: any = {}) {
	        return new ViewedFile(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.blob = source["blob"];
	    }
	}
	
	

}

export namespace event {
	
	export class Limit {
	    name: string;
	    max: number;
	    used: number;
	    unpriced?: number;
	
	    static createFrom(source: any = {}) {
	        return new Limit(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.max = source["max"];
	        this.used = source["used"];
	        this.unpriced = source["unpriced"];
	    }
	}
	export class Usage {
	    inputTokens: number;
	    cacheWriteTokens: number;
	    cacheReadTokens: number;
	    outputTokens: number;
	    turns: number;
	    costMicros?: number;
	    costSource?: string;
	    premiumRequests?: number;
	
	    static createFrom(source: any = {}) {
	        return new Usage(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.inputTokens = source["inputTokens"];
	        this.cacheWriteTokens = source["cacheWriteTokens"];
	        this.cacheReadTokens = source["cacheReadTokens"];
	        this.outputTokens = source["outputTokens"];
	        this.turns = source["turns"];
	        this.costMicros = source["costMicros"];
	        this.costSource = source["costSource"];
	        this.premiumRequests = source["premiumRequests"];
	    }
	}

}

